#!/usr/bin/env python3
"""Generate a disposable Staging source with a synthetic, lawful audio payload."""

import argparse
import hashlib
import io
import json
from datetime import datetime, timezone
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import re
import struct
from urllib.parse import parse_qs, quote, unquote, urlsplit
import wave

DEFINITION = "homelabbookfixture"
WORKS = {
    "missing": ("OL262421W", "The Adventures of Sherlock Holmes", "Arthur Conan Doyle"),
    "ambiguous": ("OL66554W", "Pride and Prejudice", "Jane Austen"),
    "playable": ("OL85892W", "Dracula", "Bram Stoker"),
}


def bencode(value):
    if isinstance(value, int):
        return f"i{value}e".encode()
    if isinstance(value, bytes):
        return str(len(value)).encode() + b":" + value
    return b"d" + b"".join(
        bencode(key) + bencode(value[key]) for key in sorted(value)
    ) + b"e"


def make_release(root, role, suffix, webseed):
    _, title, author = WORKS[role]
    release = f"{title} {author} English Audiobook WAV {suffix}"
    name = release + ".wav"
    data = io.BytesIO()
    with wave.open(data, "wb") as audio:
        audio.setparams((1, 2, 8000, 0, "NONE", "not compressed"))
        audio.writeframes(bytes(8000 * 2 * 12))
    def chunk(key, content):
        return key + struct.pack("<I", len(content)) + content + b"\0" * (len(content) % 2)

    tags = chunk(b"LIST", b"INFO" + chunk(b"INAM", title.encode() + b"\0")
                 + chunk(b"IART", author.encode() + b"\0"))
    wave_bytes = data.getvalue()
    payload = wave_bytes[:4] + struct.pack("<I", len(wave_bytes) + len(tags) - 8) + wave_bytes[8:] + tags
    size = 16384
    info = {
        b"name": name.encode(), b"length": len(payload), b"piece length": size,
        b"pieces": b"".join(
            hashlib.sha1(payload[i:i+size]).digest() for i in range(0, len(payload), size)
        ),
    }
    torrent = bencode({b"info": info, b"url-list": (webseed + quote(name)).encode()})
    digest = hashlib.sha1(bencode(info)).hexdigest()
    (root / name).write_bytes(payload)
    (root / (digest + ".torrent")).write_bytes(torrent)
    return {"title": release, "hash": digest, "size": len(payload),
            "date": datetime.now(timezone.utc).isoformat()}


def start(root, base, webseed, port, user):
    root.mkdir(parents=True, exist_ok=True)
    releases = {
        "missing": [],
        "ambiguous": [make_release(root, "ambiguous", n, webseed) for n in ("A", "B")],
        "playable": [make_release(root, "playable", "Fixture", webseed)],
    }
    selected = releases["playable"][0]
    (root / "legal-audiobook.yaml").write_text(json.dumps({
        "apiVersion": "homelab.media-stack/legal-audiobook/v1alpha1",
        "kind": "LegalAudiobookFixture",
        "spec": {"username": user, "releaseTitle": selected["title"] + ".wav",
                 "infoHash": selected["hash"], "timeout": "10m",
                 "ambiguousInfoHashes": [entry["hash"] for entry in releases["ambiguous"]],
                 "sourceLog": "queries.jsonl",
                 **{key: dict(zip(("workId", "title", "author"), value))
                    for key, value in WORKS.items()}},
    }, indent=2) + "\n")
    receipts = root / "queries.jsonl"
    receipts.write_text("")
    (root / f"{DEFINITION}.yml").write_text(f"""id: {DEFINITION}
name: Homelab Audiobook Fixture
description: Controlled audiobook source for disposable Staging
language: en-US
type: public
encoding: UTF-8
links: [{json.dumps(base)}]
caps:
  categorymappings:
    - {{id: audiobook, cat: Audio/Audiobook}}
  modes:
    search: [q]
    book-search: [q]
search:
  paths:
    - path: search
      response: {{type: json}}
  inputs:
    q: "{{{{ .Keywords }}}}"
  rows:
    selector: releases
  fields:
    category: {{text: audiobook}}
    title: {{selector: title}}
    details: {{selector: hash}}
    download:
      selector: hash
      filters:
        - name: append
          args: .torrent
    date: {{selector: date}}
    size: {{selector: size}}
    seeders: {{text: 25}}
    leechers: {{text: 0}}
""")

    class Source(AudioWebseed):
        def do_GET(self):
            url = urlsplit(self.path)
            if url.path == "/search":
                query = parse_qs(url.query).get("q", [""])[0].casefold()
                role = next((role for role, (_, title, _) in WORKS.items()
                             if title.casefold() in query), None)
                records = releases[role] if role else releases["playable"] if not query else []
                self.send(json.dumps({"releases": records}).encode(), "application/json")
                if role:
                    with receipts.open("a") as log:
                        log.write(json.dumps({"workId": WORKS[role][0], "results": len(records)}) + "\n")
                return
            name = url.path.removeprefix("/")
            if name in {r["hash"] + ".torrent" for group in releases.values() for r in group}:
                self.send((root / name).read_bytes(), "application/x-bittorrent")
                return
            super().do_GET()

    Source.root = root
    with ThreadingHTTPServer(("0.0.0.0", port), Source) as server:
        print(f"Serving disposable source on port {port}. Generated fixtures under {root}.", flush=True)
        server.serve_forever()


class AudioWebseed(BaseHTTPRequestHandler):
    def send(self, body, content_type):
        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        leaf = unquote(urlsplit(self.path).path.removeprefix("/"))
        path = self.root / leaf
        if Path(leaf).name != leaf or path.suffix != ".wav" or not path.is_file():
            self.send_error(404)
            return
        data = path.read_bytes()
        request_range = self.headers.get("Range")
        if not request_range:
            self.send(data, "audio/wav")
            return
        match = re.fullmatch(r"bytes=(\d+)-(\d*)", request_range)
        if not match or int(match[1]) >= len(data):
            self.send_error(416)
            return
        start = int(match[1])
        end = min(int(match[2]), len(data) - 1) if match[2] else len(data) - 1
        if end < start:
            self.send_error(416)
            return
        self.send_response(206)
        self.send_header("Content-Type", "audio/wav")
        self.send_header("Content-Range", f"bytes {start}-{end}/{len(data)}")
        self.send_header("Content-Length", str(end - start + 1))
        self.end_headers()
        self.wfile.write(data[start:end + 1])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("directory", type=Path, help="new temporary output directory")
    parser.add_argument("--port", type=int, default=18771)
    parser.add_argument("--base", help="HTTP URL of this source as seen by Prowlarr")
    parser.add_argument("--webseed", help="HTTP URL of the static files as seen by qBittorrent")
    parser.add_argument("--username", default="staging_reader")
    parser.add_argument("--seed-only", action="store_true")
    args = parser.parse_args()
    if args.seed_only:
        AudioWebseed.root = args.directory
        with ThreadingHTTPServer(("127.0.0.1", args.port), AudioWebseed) as server:
            server.serve_forever()
        raise SystemExit
    if not args.base or not args.webseed:
        parser.error("--base and --webseed are required when generating the source")
    if args.directory.exists() and any(args.directory.iterdir()):
        parser.error("use a fresh output directory")
    start(args.directory, args.base.rstrip("/") + "/", args.webseed.rstrip("/") + "/", args.port, args.username)

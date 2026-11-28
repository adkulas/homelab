#!/usr/bin/env python3
"""Offline Docker boundary for the disposable rehearsal command."""

import json
import os
from pathlib import Path
import socket
import sys
import time

args = sys.argv[1:]
mode = os.environ["REHEARSAL_TEST_MODE"]
root = Path(os.environ["REHEARSAL_TEST_STATE"])
label = "com.homelab.media-rehearsal.run"
project_label = "com.docker.compose.project"
gluetun = root / "gluetun.json"

with (root / "calls.jsonl").open("a") as calls:
    calls.write(json.dumps(args) + "\n")

if args == ["--version"]:
    print("Docker version 29.0.0")
elif args == ["context", "show"]:
    print("default")
elif args[0] == "info":
    if mode == "daemon":
        sys.exit(1)
    print(json.dumps({
        "ID": "testdaemon01", "Name": socket.gethostname(), "OSType": "linux",
        "OperatingSystem": "Linux", "ServerVersion": "29.0.0",
    }))
elif args[:3] == ["compose", "version", "--short"]:
    print("2.40.0")
elif args[0] == "run":
    if mode == "tun":
        print("error gathering device information: /dev/net/tun is unavailable", file=sys.stderr)
        sys.exit(1)
elif args[0] == "compose":
    file_index = args.index("-f")
    plan = sys.stdin.read()
    command = args[file_index + 2:]
    project = args[args.index("--project-name") + 1]
    if command == ["config", "--quiet"]:
        if mode == "simultaneous":
            (root / (project + ".planned")).touch()
            deadline = time.monotonic() + 10
            while len(list(root.glob("*.planned"))) < 2:
                if time.monotonic() >= deadline:
                    sys.exit("both preflight runs did not reach the plan barrier")
                time.sleep(0.05)
    elif command == ["up", "-d", "--no-deps", "gluetun"]:
        gluetun.write_text(json.dumps({
            project_label: project, label: project.removeprefix("media-rehearsal-"),
        }))
        if mode == "port-race":
            print("bind: address already in use", file=sys.stderr)
            sys.exit(1)
    elif command[:2] == ["port", "gluetun"]:
        print("127.0.0.1:" + command[-1])
    elif command[0] == "ps":
        print(json.dumps({"State": "running", "Health": "starting" if mode in ("wait", "retry") else "unhealthy" if mode == "auth" else "healthy"}))
    elif command[0] == "logs":
        if mode in ("auth", "retry"):
            print("AUTH_FAILED sentinel-vpn-user sentinel-vpn-password Bearer sentinel-token Set-Cookie: sentinel-cookie 203.0.113.44")
    else:
        sys.exit(f"unexpected Compose call: {command}")
elif len(args) > 1 and args[1] == "ls":
    if args[0] == "container":
        for name, path in [("gluetun", gluetun), ("unrelated", root / "unrelated.json")]:
            if not path.exists():
                continue
            labels = json.loads(path.read_text())
            filter_arg = args[args.index("--filter") + 1]
            if filter_arg.startswith("label="):
                key, value = filter_arg.removeprefix("label=").split("=", 1)
                match = labels.get(key) == value
            else:
                match = filter_arg.removeprefix("name=") in labels.get(project_label, "")
            if match:
                print(name)
elif args[:2] == ["container", "inspect"]:
    print((root / (args[-1] + ".json")).read_text())
elif args[:2] == ["container", "rm"]:
    if mode == "retry":
        sys.exit(1)
    (root / (args[-1] + ".json")).unlink()
else:
    sys.exit(f"unexpected Docker call: {args}")

"""Bootstrap the pinned Calibre-Web Automated image before its port is published."""
import json
import os
from pathlib import Path
import shutil
import sqlite3
import sys
import tempfile

from werkzeug.security import check_password_hash, generate_password_hash

app = Path("/app/calibre-web-automated")
sys.path.insert(0, str(app / "scripts"))
from cwa_db import CWA_DB

config = Path("/config")
db = config / "app.db"
pending_restart = config / ".media-stack-download-policy-restart"


def formats(value):
    return {f.strip().lower() for f in value.split(",") if f.strip()}


def conversion_policy(connection):
    current = connection.execute(
        "SELECT auto_convert, auto_convert_target_format, auto_convert_retained_formats, "
        "auto_convert_ignored_formats, auto_ingest_ignored_formats FROM cwa_settings"
    ).fetchone()
    _, _, retained, ignore_convert, ignore_ingest = current
    desired = (1, "azw3", ",".join(sorted(formats(retained) | {"epub"})),
               ",".join(sorted(formats(ignore_convert) - {"epub"})),
               ",".join(sorted(formats(ignore_ingest) - {"epub"})))
    return current, desired


observe = sys.argv[1:] == ["observe"]
uid, gid = int(os.environ["PUID"]), int(os.environ["PGID"])
if not observe:
    os.chown(config, uid, gid)
os.setgroups([])
os.setgid(gid)
os.setuid(uid)
if observe:
    with sqlite3.connect("file:/config/cwa.db?mode=ro", uri=True) as con:
        current, desired = conversion_policy(con)
    with sqlite3.connect(f"file:{db}?mode=ro", uri=True) as con:
        embed_on_download, = con.execute("SELECT config_embed_metadata FROM settings").fetchone()
    print("calibre-ready" if current == desired and embed_on_download == 0 and not pending_restart.exists() else "drift")
    sys.exit(0)

credentials = json.load(sys.stdin)
username, password = credentials["username"], credentials["password"]
if not username or not password:
    raise ValueError("missing household credentials")

fresh = not db.exists()
if fresh:
    # Publish a fully credentialed database. A retry after a failed first run
    # cannot mistake the image's example database for an initialized account.
    with tempfile.TemporaryDirectory(dir=config) as tmp:
        target = Path(tmp) / "app.db"
        shutil.copyfile(app / "empty_library/app.db", target)
        with sqlite3.connect(target) as con:
            changed = con.execute("UPDATE user SET name = ?, password = ? WHERE id = 1 AND (role & 1) = 1",
                                  (username, generate_password_hash(password)))
            if changed.rowcount != 1:
                raise ValueError("missing initial local account")
            con.execute("DELETE FROM flask_settings")
            con.execute("UPDATE settings SET config_anonbrowse=0, config_public_reg=0, config_login_type=0, config_embed_metadata=0")
        os.replace(target, db)

# Calibre-Web normally exports a new file with catalog metadata embedded.
# Serve the retained original format directly on authenticated downloads.
with sqlite3.connect(db) as con:
    if not fresh and username != "admin":
        con.execute("BEGIN IMMEDIATE")
        account = con.execute("SELECT name, password FROM user WHERE id = 1 AND (role & 1) = 1").fetchone()
        if account is None or not check_password_hash(account[1], password):
            raise ValueError("cannot authenticate the original local administrator")
        if account[0] != username:
            collision = con.execute("SELECT 1 FROM user WHERE lower(name) = lower(?) AND id != 1", (username,)).fetchone()
            if account[0] != "admin" or collision:
                raise ValueError("configured username cannot replace the existing local account")
            pending_restart.touch(mode=0o600, exist_ok=True)
            con.execute("UPDATE user SET name = ? WHERE id = 1", (username,))
    embed_on_download, = con.execute("SELECT config_embed_metadata FROM settings").fetchone()
    if embed_on_download != 0:
        # A later apply must still recreate a running process if this apply
        # stops after changing the database and before replacing the service.
        pending_restart.touch(mode=0o600, exist_ok=True)
        con.execute("UPDATE settings SET config_embed_metadata=0")

settings = CWA_DB()
with settings.con as con:
    current, desired = conversion_policy(con)
    if current != desired:
        con.execute("UPDATE cwa_settings SET auto_convert=?, auto_convert_target_format=?, "
                    "auto_convert_retained_formats=?, auto_convert_ignored_formats=?, auto_ingest_ignored_formats=?",
                    desired)
print("calibre-ready-restart" if pending_restart.exists() else "calibre-ready")

#!/usr/bin/env python3
"""Back up or restore a stopped, claimed gateway using the supplied Compose project."""

import argparse
import hashlib
import json
import os
from pathlib import Path, PurePosixPath
import subprocess
import sys
import tarfile


def describe(stream):
    digest = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
    stream.seek(0)
    files = {}
    claimed = False
    with tarfile.open(fileobj=stream, mode="r:gz") as archive:
        for entry in archive:
            path = PurePosixPath(entry.name)
            if path.is_absolute() or ".." in path.parts or str(path) in files:
                raise ValueError("Unexpected or duplicate archive path")
            if entry.isdir():
                files[str(path)] = None
            elif entry.isfile() and path.parts:
                files[str(path)] = entry.size
                if str(path) == "settings.json":
                    settings = json.load(archive.extractfile(entry))
                    password = settings.get("passwordHash") if isinstance(settings, dict) else None
                    claimed = isinstance(password, str) and password.startswith("$2") and len(password) == 60
            else:
                raise ValueError("Refusing a link or special file in the backup")
    if not claimed:
        raise ValueError("Missing claimed settings.json. Check the project and volume.")
    stream.seek(0)
    return {"sha256": digest.hexdigest(), "files": files}


def require_stopped(volume):
    if subprocess.check_output(["docker", "ps", "-q", "--filter", "volume=" + volume]).strip():
        raise ValueError(f"Stop all containers using {volume} first")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("action", choices=("backup", "restore"))
    parser.add_argument("archive", type=Path)
    args = parser.parse_args()
    os.umask(0o077)
    manifest = Path(str(args.archive) + ".manifest.json")
    compose = ["docker-compose"] if os.getenv("COMPOSE") == "docker-compose" else ["docker", "compose"]
    config = json.loads(subprocess.check_output(compose + ["config", "--format", "json"]))
    project = config["name"]
    volume = project + "_ts-egress-data"
    mount, = config["services"]["ts-egress"]["volumes"]
    if (mount["target"] != "/data" or mount["type"] != "volume" or
            mount["source"] != "ts-egress-data" or config["volumes"]["ts-egress-data"]["name"] != volume):
        raise ValueError("Expected the supplied Compose project volume at /data")
    # Match the gateway's directory lock for the entire copy, including the
    # empty-volume check. A concurrent start must not race a partial restore.
    lock = """
        exec 9</data
        flock -n 9 || { echo 'Cannot lock gateway state' >&2; exit 1; }
    """
    run = compose + ["-p", project, "run", "--rm", "--no-deps", "-T", "--entrypoint", "sh",
                     "ts-egress", "-ec"]
    require_stopped(volume)

    if args.action == "backup":
        # Compose run would otherwise create a missing volume in a mistyped project.
        subprocess.run(["docker", "volume", "inspect", volume], stdout=subprocess.DEVNULL, check=True)
        with args.archive.open("x+b") as stream:
            try:
                subprocess.run(run + [lock + "tar -C /data -czf - ."],
                               stdout=stream, check=True)
                stream.seek(0)
                summary = describe(stream)
                with manifest.open("x") as output:
                    json.dump({"project": project, **summary}, output, indent=2, sort_keys=True)
            except BaseException:
                args.archive.unlink()
                raise
        print(f"Verified {volume}. Keep {args.archive} and {manifest} together.")
    else:
        # Pass the same verified file descriptor at offset zero to Docker.
        with args.archive.open("rb", buffering=0) as stream:
            saved = json.loads(manifest.read_bytes())
            if describe(stream) != {"sha256": saved["sha256"], "files": saved["files"]}:
                raise ValueError("Archive checksum or file list differs from the manifest")
            source = saved["project"] + "_ts-egress-data"
            require_stopped(source)
            # Check inside the same container that writes the data. Never start the gateway.
            subprocess.run(run + [lock + """
                entries=$(ls -A /data)
                test -z "$entries" || { echo 'Restore volume is not empty' >&2; exit 1; }
                umask 077
                tar -C /data -xzf -
                test -s /data/settings.json
            """], stdin=stream, check=True)
        print(f"Restored {source} to {volume}. Gateway remains stopped.")


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        sys.exit(f"State archive failed. Docker exited with status {error.returncode}.")
    except (EOFError, OSError, ValueError, KeyError, TypeError, tarfile.TarError) as error:
        sys.exit(f"State archive failed: {error}")

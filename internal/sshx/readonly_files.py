# Executed on the SSH host with a fixed program and separately encoded arguments.
import base64
import hashlib
import json
import os
import signal
import stat
import sys

if (not all(hasattr(os, name) for name in ("O_NOFOLLOW", "O_DIRECTORY", "O_NONBLOCK"))
        or os.open not in os.supports_dir_fd or os.stat not in os.supports_dir_fd
        or os.stat not in os.supports_follow_symlinks or os.scandir not in os.supports_fd):
    sys.exit("Remote file tools require descriptor-relative opens and directory scans")

DIRECTORY = os.O_RDONLY | os.O_NOFOLLOW | os.O_DIRECTORY
FILE = os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK
MAX_ENTRIES = 2000
MAX_HASH_BYTES = 64 << 20
MAX_SCAN_BYTES = 64 << 20


def open_directory(root, parts):
    current = os.dup(root)
    try:
        for component in parts:
            next_fd = os.open(component, DIRECTORY, dir_fd=current)
            os.close(current)
            current = next_fd
        return current
    except BaseException:
        os.close(current)
        raise


def open_regular(parent, name):
    before = os.stat(name, dir_fd=parent, follow_symlinks=False)
    if not stat.S_ISREG(before.st_mode) or before.st_nlink != 1:
        raise ValueError("regular file required")
    fd = os.open(name, FILE, dir_fd=parent)
    info = os.fstat(fd)
    if not os.path.samestat(before, info) or not stat.S_ISREG(info.st_mode) or info.st_nlink != 1:
        os.close(fd)
        raise ValueError("regular file required")
    return os.fdopen(fd, "rb")


def read_lines(parent, name, args):
    rows = []
    match = args.get("contains", "").encode()
    count = args.get("start", 0)
    offset = args.get("offset", 0)
    scanned = 0
    with open_regular(parent, name) as source:
        before = os.fstat(source.fileno())
        version = "%s:%s:%s:%s:%s" % (before.st_dev, before.st_ino, before.st_size, before.st_mtime_ns, before.st_ctime_ns)
        if args.get("version", version) != version or offset > before.st_size:
            raise ValueError("file changed since the preceding page")
        source.seek(offset)
        while len(rows) < args["limit"] and scanned < MAX_SCAN_BYTES:
            line = source.readline(65537)
            if not line:
                break
            if len(line) > 65536:
                raise ValueError("line exceeds 64 KiB")
            count += 1
            scanned += len(line)
            if count >= args["first_line"] and match in line:
                rows.append({"number": count, "text": line.rstrip(b"\r\n").decode("utf-8", "replace")})
        after = os.fstat(source.fileno())
        if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (after.st_size, after.st_mtime_ns, after.st_ctime_ns):
            raise ValueError("file changed while reading")
        more = source.tell() < after.st_size
        return {"lines": rows, "offset": source.tell(), "number": count, "more": more, "version": version}


def digest(fd, name, budget):
    with open_regular(fd, name) as source:
        before = os.fstat(source.fileno())
        if before.st_size > budget:
            raise ValueError("directory comparison exceeds 64 MiB")
        sha = hashlib.sha256()
        remaining = before.st_size
        while remaining:
            chunk = source.read(min(65536, remaining))
            if not chunk:
                raise ValueError("file changed while hashing")
            sha.update(chunk)
            remaining -= len(chunk)
        after = os.fstat(source.fileno())
        if (before.st_size, before.st_mtime_ns, before.st_ctime_ns) != (after.st_size, after.st_mtime_ns, after.st_ctime_ns):
            raise ValueError("file changed while hashing")
        return {"kind": "file", "size": before.st_size, "sha256": sha.hexdigest()}


def directory_entries(root, args, compare):
    entries = {}
    skipped = 0
    budget = MAX_HASH_BYTES
    visited = 0

    def walk(fd, prefix, depth):
        nonlocal skipped, visited, budget
        if depth > 32:
            raise ValueError("directory exceeds maximum depth")
        with os.scandir(fd) as children:
            for child in children:
                visited += 1
                if visited > MAX_ENTRIES:
                    raise ValueError("directory exceeds 2000 entries")
                name = child.name
                path = prefix + name
                try:
                    encoded = path.encode("utf-8")
                except UnicodeEncodeError:
                    skipped += 1
                    continue
                if len(encoded) > 2048 or any(char in path for char in "\\:\r\n"):
                    skipped += 1
                    continue
                if child.is_symlink() or not (child.is_file(follow_symlinks=False) or child.is_dir(follow_symlinks=False)):
                    skipped += 1
                    continue
                if child.is_dir(follow_symlinks=False):
                    if compare or args.get("contains", "") in path:
                        entries[path] = {"kind": "directory"}
                    nested = os.open(name, DIRECTORY, dir_fd=fd)
                    try:
                        walk(nested, path + "/", depth + 1)
                    finally:
                        os.close(nested)
                elif compare:
                    entry = digest(fd, name, budget)
                    budget -= entry["size"]
                    entries[path] = entry
                elif child.stat(follow_symlinks=False).st_nlink != 1:
                    skipped += 1
                elif args.get("contains", "") in path:
                    entries[path] = {"kind": "file"}

    walk(root, "", 0)
    if compare:
        return {"entries": entries, "skipped": skipped}
    names = sorted(entries)
    version = hashlib.sha256("\0".join(names).encode()).hexdigest()
    if args.get("version", version) != version:
        raise ValueError("directory changed since the preceding page")
    start = args.get("start", 0)
    end = start + args["limit"]
    return {"paths": names[start:end], "more": len(names) > end, "skipped": skipped,
            "number": end, "version": version}


def main():
    signal.alarm(6)
    root, operation, arguments = [json.loads(base64.b64decode(value)) for value in sys.argv[1:]]
    root_parts = root[1:].split("/") if root != "/" else []
    if not root.startswith("/") or any(part in ("", ".", "..") for part in root_parts):
        raise ValueError("absolute directory required")
    slash = os.open("/", DIRECTORY)
    try:
        anchor = open_directory(slash, root_parts)
    finally:
        os.close(slash)
    try:
        relative = arguments.get("path", ".")
        parts = relative.split("/") if relative != "." else []
        if any(component in ("", ".", "..") for component in parts):
            raise ValueError("relative path required")
        if operation == "lines":
            parent = open_directory(anchor, parts[:-1])
            try:
                result = read_lines(parent, parts[-1], arguments)
            finally:
                os.close(parent)
        else:
            directory = open_directory(anchor, parts)
            try:
                result = directory_entries(directory, arguments, operation == "manifest")
            finally:
                os.close(directory)
        print(json.dumps(result, ensure_ascii=True, separators=(",", ":")))
    finally:
        os.close(anchor)


def run_file_program(entry):
    try:
        entry()
    except (OSError, ValueError) as error:
        sys.exit(error.strerror if isinstance(error, OSError) else str(error))

import fcntl

MAX_MANAGED_BYTES = 4 << 20
BACKUP_PREFIX = ".termferry-change-"


def managed_parts(path):
    parts = path.split("/")
    if any(not part or part in (".", "..") or part.startswith(BACKUP_PREFIX) for part in parts):
        raise ValueError("invalid managed file path")
    return parts


def identity(info):
    return [info.st_dev, info.st_ino]


def file_stamp(info):
    return identity(info) + [info.st_size, info.st_mode, info.st_uid, info.st_gid,
                             info.st_mtime_ns, info.st_ctime_ns]


def snapshot(parent, name):
    try:
        before = os.stat(name, dir_fd=parent, follow_symlinks=False)
    except FileNotFoundError:
        return None
    with open_regular(parent, name) as stream:
        data = stream.read(MAX_MANAGED_BYTES + 1)
        current = os.fstat(stream.fileno())
    after = os.stat(name, dir_fd=parent, follow_symlinks=False)
    if len(data) > MAX_MANAGED_BYTES:
        raise ValueError("file exceeds 4 MiB")
    if file_stamp(before) != file_stamp(current) or file_stamp(current) != file_stamp(after):
        raise ValueError("file changed while reading")
    return {"stamp": file_stamp(after), "data": base64.b64encode(data).decode(),
            "sha256": hashlib.sha256(data).hexdigest()}


def file_metadata(file):
    if file is None:
        return None
    return {key: file[key] for key in ("stamp", "sha256")}


def content_matches(actual, expected):
    if actual is None or expected is None:
        return actual is None and expected is None
    return (actual["sha256"] == expected["sha256"] and
            actual["stamp"][3:6] == expected["stamp"][3:6])


def same_install(actual, expected):
    return (content_matches(actual, expected) and
            (actual is None or actual["stamp"][:2] == expected["stamp"][:2]))


def create_file(directory, name, data, stamp=None):
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW
    with os.fdopen(os.open(name, flags, 0o600, dir_fd=directory), "wb") as stream:
        stream.write(data)
        stream.flush()
        if stamp is not None:
            info = os.fstat(stream.fileno())
            if [info.st_uid, info.st_gid] != stamp[4:6]:
                os.fchown(stream.fileno(), *stamp[4:6])
            os.fchmod(stream.fileno(), stamp[3] & 0o777)
        os.fsync(stream.fileno())


def load_journal(backup, expected):
    with open_regular(backup, "journal") as stream:
        data = stream.read(1 << 20)
    if hashlib.sha256(data).hexdigest() != expected:
        raise ValueError("backup journal checksum mismatch")
    return json.loads(data)


def checks(root, entries):
    opened = []
    try:
        for entry in entries:
            parts = managed_parts(entry["path"])
            parent = open_directory(root, parts[:-1])
            opened.append((entry, parent, parts[-1]))
            if identity(os.fstat(parent)) != entry["parent"]:
                raise ValueError("target parent was replaced")
        return opened
    except BaseException:
        for _, parent, _ in opened:
            os.close(parent)
        raise


def require_original(opened):
    for entry, parent, name in opened:
        if file_metadata(snapshot(parent, name)) != entry["before"]:
            raise ValueError("target changed since preview")


def check_backup(backup, entries):
    for index, entry in enumerate(entries):
        for prefix, key in (("old", "before"), ("new", "after")):
            expected = entry[key]
            actual = snapshot(backup, prefix + str(index))
            if expected is not None and not (same_install(actual, expected) if key == "after" else content_matches(actual, expected)):
                raise ValueError("backup or staged upload checksum mismatch")


def prepare_backup(root, token, entries, release, observed):
    opened = checks(root, entries)
    try:
        require_original(opened)
        os.mkdir(token, 0o700, dir_fd=root)
        backup = os.open(token, DIRECTORY, dir_fd=root)
        try:
            for index, (entry, parent, name) in enumerate(opened):
                old = snapshot(parent, name)
                if file_metadata(old) != entry["before"]:
                    raise ValueError("target changed during backup")
                if old is not None:
                    if old["stamp"][3] & 0o7000:
                        raise ValueError("special permission bits are unsupported")
                    create_file(backup, "old" + str(index), base64.b64decode(old["data"]), old["stamp"])
                data = entry.pop("data", None)
                if data is not None:
                    decoded = base64.b64decode(data, validate=True)
                    if len(decoded) > MAX_MANAGED_BYTES or hashlib.sha256(decoded).hexdigest() != entry["hash"]:
                        raise ValueError("staged upload checksum mismatch")
                    staged_name = "new" + str(index)
                    create_file(backup, staged_name, decoded, old["stamp"] if old else None)
                    if old is None and entry.get("executable"):
                        staged = os.open(staged_name, FILE, dir_fd=backup)
                        try:
                            os.fchmod(staged, 0o700)
                            os.fsync(staged)
                        finally:
                            os.close(staged)
                    entry["after"] = file_metadata(snapshot(backup, staged_name))
                else:
                    entry["after"] = None
            check_backup(backup, entries)
            journal = json.dumps({"entries": entries, "release": release, "observed": observed}).encode()
            create_file(backup, "journal", journal)
            os.fsync(backup)
            os.fsync(root)
            return {"journalHash": hashlib.sha256(journal).hexdigest()}
        finally:
            os.close(backup)
    finally:
        for _, parent, _ in opened:
            os.close(parent)


def install_file(source, staged, destination, name):
    # Link establishes the new name atomically and never overwrites an
    # entry installed by another process between the checks and commit.
    os.link(staged, name, src_dir_fd=source, dst_dir_fd=destination, follow_symlinks=False)
    os.unlink(staged, dir_fd=source)


def claim_file(parent, name, backup, saved, expected, precise):
    before = snapshot(parent, name)
    if (file_metadata(before) != expected if precise else not same_install(before, expected)):
        raise ValueError("target changed before commit")
    os.rename(name, saved, src_dir_fd=parent, dst_dir_fd=backup)
    try:
        claimed = snapshot(backup, saved)
        if not same_install(claimed, expected) or (precise and claimed["stamp"][:-1] != expected["stamp"][:-1]):
            raise ValueError("target changed during commit")
    except (OSError, ValueError):
        install_file(backup, saved, parent, name)
        raise
    os.fsync(backup)
    os.fsync(parent)


def apply_entries(backup, opened):
    require_original(opened)
    check_backup(backup, [entry for entry, _, _ in opened])
    for index, (entry, parent, name) in enumerate(opened):
        key = str(index)
        if entry["before"] is not None:
            claim_file(parent, name, backup, "removed" + key, entry["before"], True)
        if entry["after"] is not None:
            install_file(backup, "new" + key, parent, name)
        os.fsync(parent)
        os.fsync(backup)


def restore_entries(backup, opened):
    for index in reversed(range(len(opened))):
        entry, parent, name = opened[index]
        current = snapshot(parent, name)
        key = str(index)
        saved = "removed" + key
        if same_install(current, entry["before"]):
            continue
        if current is not None:
            if entry["after"] is None or not same_install(current, entry["after"]):
                raise ValueError("target changed after apply, manual recovery required")
            claim_file(parent, name, backup, "failed" + key, entry["after"], False)
        if entry["before"] is not None:
            if not same_install(snapshot(backup, saved), entry["before"]):
                raise ValueError("original file cannot be identified")
            if not content_matches(snapshot(backup, "old" + key), entry["before"]):
                raise ValueError("backup checksum mismatch")
            install_file(backup, saved, parent, name)
        os.fsync(parent)
        os.fsync(backup)


def managed_operation(root, args):
    operation = args["operation"]
    if operation == "snapshot":
        files = []
        total = 0
        for path in args["paths"]:
            parts = managed_parts(path)
            parent = open_directory(root, parts[:-1])
            try:
                file = snapshot(parent, parts[-1])
                total += len(file["data"]) if file else 0
                if total > (MAX_MANAGED_BYTES * 4 // 3) + 4:
                    raise ValueError("operation exceeds 4 MiB")
                files.append({"parent": identity(os.fstat(parent)), "file": file})
            finally:
                os.close(parent)
        return {"files": files, "root": identity(os.fstat(root))}
    if operation == "inspect_release":
        return {"container": inspect_release(args["release"])}
    if operation != "release_status" and args["rootIdentity"] != identity(os.fstat(root)):
        raise ValueError("authorized root was replaced")
    token = args["backup"]
    if not token.startswith(BACKUP_PREFIX) or len(token) != len(BACKUP_PREFIX) + 36 or "/" in token:
        raise ValueError("invalid backup name")
    fcntl.flock(root, fcntl.LOCK_EX)
    if operation == "release_status" and not exists(root, token):
        return {"status": "absent"}
    if operation == "backup":
        release = args.get("release")
        observed = args.get("observed", "")
        if release and inspect_release(release) != observed:
            raise ValueError("release target changed before backup")
        return prepare_backup(root, token, args["entries"], release, observed)
    backup = os.open(token, DIRECTORY, dir_fd=root)
    try:
        if operation == "release_status":
            return {"status": release_status(backup)}
        journal = load_journal(backup, args["journalHash"])
        entries, release = journal["entries"], journal["release"]
        opened = checks(root, entries)
        try:
            if operation == "verify_backup":
                require_original(opened)
                check_backup(backup, entries)
            elif operation == "apply":
                if release:
                    if inspect_release(release) != journal["observed"]:
                        raise ValueError("release target changed during approval")
                    create_file(backup, "apply-started", b"")
                    os.fsync(backup)
                apply_entries(backup, opened)
                if release:
                    activate_release(backup, release, journal["observed"])
            elif operation == "restore":
                if release and exists(backup, "released"):
                    raise ValueError("release was recorded as successful, inspect its status")
                restore_entries(backup, opened)
                if release:
                    restore_release(backup, release)
                    create_file(backup, "restored", b"")
                    os.fsync(backup)
            elif operation in ("verify", "verify_restored", "inspect_applied"):
                expected = "before" if operation == "verify_restored" else "after"
                for entry, parent, name in opened:
                    if not same_install(snapshot(parent, name), entry[expected]):
                        raise ValueError("target checksum or file metadata mismatch")
                if release:
                    release_health(release)
                    if operation == "inspect_applied" and not exists(backup, "released"):
                        raise ValueError("release completion marker unavailable")
                    if operation == "verify":
                        create_file(backup, "released", b"")
                        os.fsync(backup)
            else:
                raise ValueError("unknown managed file operation")
        finally:
            for _, parent, _ in opened:
                os.close(parent)
    finally:
        os.close(backup)
    return {}


def managed_main():
    args = json.load(sys.stdin)
    signal.alarm(22 if args.get("serviceRelease") else 6)
    if args["root"] == "":
        root = os.dup(3)
    else:
        parts = args["root"].split("/")[1:]
        if not args["root"].startswith("/") or any(part in ("", ".", "..") for part in parts):
            raise ValueError("absolute managed directory required")
        slash = os.open("/", DIRECTORY)
        try:
            root = open_directory(slash, parts)
        finally:
            os.close(slash)
    try:
        print(json.dumps(managed_operation(root, args), separators=(",", ":")))
    finally:
        os.close(root)

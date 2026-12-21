import http.client
import re
import subprocess


def release_command(*args):
    try:
        result = subprocess.run(args, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                                stderr=subprocess.PIPE, timeout=8, check=True)
    except subprocess.CalledProcessError as error:
        raise ValueError("%s %s failed: %s" % (args[0], args[1], error.stderr[-1024:].decode(errors="replace")))
    except subprocess.TimeoutExpired:
        raise ValueError("%s %s timed out" % (args[0], args[1]))
    return result.stdout


def release_health(release):
    checks = release.get("healthChecks") or [{"port": release["healthPort"], "path": release["healthPath"]}]
    for check in checks:
        endpoint = "127.0.0.1:%d%s" % (check["port"], check["path"])
        connection = http.client.HTTPConnection("127.0.0.1", check["port"], timeout=2)
        try:
            connection.request("GET", check["path"], headers={"Connection": "close"})
            status = connection.getresponse().status
            if not 200 <= status < 300:
                raise ValueError("release health check returned HTTP %d for %s" % (status, endpoint))
        except (OSError, http.client.HTTPException) as error:
            raise ValueError("release health check failed for %s (%s)" % (endpoint, type(error).__name__)) from error
        finally:
            connection.close()


def inspect_release(release):
    container = release.get("containerId")
    observed = ""
    if container:
        if not re.fullmatch("[a-f0-9]{64}", container):
            raise ValueError("full Docker container ID required")
        result = release_command("docker", "inspect", "--type", "container", "--format",
                                 "{{.Id}} {{.State.Running}} {{.State.StartedAt}} {{.Image}}", container)
        observed = result.decode().strip()
        if not observed.startswith(container + " true "):
            raise ValueError("release requires an existing running container")
    release_health(release)
    return observed


def activate_release(backup, release, expected):
    # Before publishing, configuration and orchestration failures leave a
    # journal that identifies which activation steps actually started.
    if release.get("nginx"):
        release_command("nginx", "-t")
    if release.get("containerId"):
        if expected and inspect_release_container(release) != expected:
            raise ValueError("Docker container changed since approval")
        create_file(backup, "docker-attempted", b"")
        os.fsync(backup)
        release_command("docker", "restart", "--time", "3", release["containerId"])
    if release.get("nginx"):
        create_file(backup, "nginx-attempted", b"")
        os.fsync(backup)
        release_command("nginx", "-s", "reload")


def inspect_release_container(release):
    return release_command("docker", "inspect", "--type", "container", "--format",
                           "{{.Id}} {{.State.Running}} {{.State.StartedAt}} {{.Image}}",
                           release["containerId"]).decode().strip()


def restore_release(backup, release):
    if exists(backup, "docker-attempted"):
        release_command("docker", "restart", "--time", "3", release["containerId"])
    if exists(backup, "nginx-attempted"):
        release_command("nginx", "-t")
        release_command("nginx", "-s", "reload")
    release_health(release)


def exists(parent, name):
    try:
        os.stat(name, dir_fd=parent, follow_symlinks=False)
        return True
    except FileNotFoundError:
        return False


def release_status(backup):
    for marker in ("released", "restored", "apply-started"):
        if exists(backup, marker):
            return marker
    return "prepared"

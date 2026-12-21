# Executed on the authenticated remote host. Only the detached worker starts
# commands. The protocol never uses a recorded PID to signal a process.
import base64
import fcntl
import json
import os
import pathlib
import shlex
import signal
import subprocess
import sys
import time
import uuid

os.umask(0o077)


def identifier(value):
    if str(uuid.UUID(value)) != value:
        raise ValueError('invalid identifier')
    return value


def write(path, value):
    temporary = path.with_name(path.name + '.' + uuid.uuid4().hex)
    temporary.write_text(json.dumps(value))
    os.replace(temporary, path)


def read(path, default=None):
    try:
        return json.loads(path.read_text())
    except FileNotFoundError:
        return default


def terminate(child):
    # The child is still ours, unreaped, when we signal its process group.
    try:
        os.killpg(child.pid, signal.SIGKILL)
    except ProcessLookupError:
        pass
    child.wait()


def worker(directory, kind, ttl):
    state = directory / 'state'
    child = None
    active = None
    input_fd = None
    deadline = time.monotonic() + ttl
    try:
        if (directory / 'cancel').exists():
            write(state, {'status': 'canceled'})
            return
        if kind == 'job':
            with (directory / 'stdout').open('wb') as out, (directory / 'stderr').open('wb') as err:
                child = subprocess.Popen(['/bin/sh', '-c', read(directory / 'command')],
                                         stdin=subprocess.DEVNULL, stdout=out, stderr=err, start_new_session=True)
        else:
            child = subprocess.Popen(['/bin/sh'], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL,
                                     stderr=subprocess.DEVNULL, start_new_session=True)
        while True:
            if (directory / 'cancel').exists() or (kind == 'shell' and time.monotonic() >= deadline):
                terminate(child)
                write(state, {'status': 'canceled'})
                return
            code = child.poll()
            if code is not None:
                write(state, {'status': 'exited', 'exitCode': code if code >= 0 else 128 - code})
                return
            if kind == 'shell':
                if active and input_fd is not None and ((active / 'input_eof').exists() or (active / 'exit').exists()):
                    os.close(input_fd)
                    input_fd = None
                if active and (active / 'exit').exists():
                    active = None
                if active is None:
                    pending = read(directory / 'pending')
                    if pending:
                        candidate = directory / identifier(pending)
                        if not (candidate / 'exit').exists():
                            active = candidate
                            command = read(active / 'command')
                            # eval executes in the same shell, preserving cd and export.
                            # A private absolute path holds each command's separate streams.
                            q = shlex.quote
                            stdin = '/dev/null'
                            if (active / 'stdin').exists():
                                stdin = str(active / 'stdin')
                                # Keep the FIFO open until the caller explicitly ends input.
                                input_fd = os.open(stdin, os.O_RDWR | os.O_NONBLOCK)
                            wrapper = ('eval ' + q(command) + ' <' + q(stdin) + ' >' + q(str(active / 'stdout')) +
                                       ' 2>' + q(str(active / 'stderr')) + '\n' +
                                       'printf "%s\\n" "$?" >' + q(str(active / 'exit.tmp')) + '\n' +
                                       'mv ' + q(str(active / 'exit.tmp')) + ' ' + q(str(active / 'exit')) + '\n')
                            child.stdin.write(wrapper.encode())
                            child.stdin.flush()
                            if input_fd is not None:
                                (active / 'input_ready').touch()
            write(state, {'status': 'running', 'heartbeat': time.time()})
            time.sleep(0.2)
    except Exception:
        if child is not None and child.poll() is None:
            terminate(child)
        write(state, {'status': 'unknown'})
    finally:
        if input_fd is not None:
            os.close(input_fd)


def status(directory, request):
    result = read(directory / 'state', {'status': 'unknown'})
    if result['status'] in ('starting', 'running') and time.time() - result.get('heartbeat', 0) > 10:
        result = {'status': 'unknown'}
    command_id = request.get('commandId')
    stream = directory
    if command_id:
        stream = directory / identifier(command_id)
        if not stream.is_dir():
            return {'status': 'unknown'}
        if (stream / 'exit').exists():
            result = {'status': 'exited', 'exitCode': int((stream / 'exit').read_text())}
        elif result['status'] == 'exited' and read(directory / 'pending') != command_id:
            result = {'status': 'unknown'}
        result['inputReady'] = (stream / 'input_ready').exists() and not (stream / 'input_eof').exists() and result['status'] == 'running'
    result.pop('heartbeat', None)
    limit = request.get('outputLimit', 32768)
    for name in ('stdout', 'stderr'):
        offset = request.get(name + 'Offset', 0)
        try:
            with (stream / name).open('rb') as source:
                source.seek(offset)
                data = source.read(limit + 1)
        except FileNotFoundError:
            data = b''
        result[name] = data[:limit].decode('utf-8', errors='replace')
        result[name + 'Offset'] = offset + min(len(data), limit)
        result['truncated'] = result.get('truncated', False) or len(data) > limit
    return result


def main(request):
    root = pathlib.Path.home() / '.termferry-agent-processes'
    directory = root / identifier(request['id'])
    operation = request['operation']
    if operation in ('job', 'shell'):
        root.mkdir(mode=0o700, exist_ok=True)
        try:
            directory.mkdir(mode=0o700)
        except FileExistsError:
            return status(directory, request)
        if operation == 'job':
            write(directory / 'command', request['command'])
        write(directory / 'kind', operation)
        write(directory / 'state', {'status': 'starting', 'heartbeat': time.time()})
        # Separate session and closed standard streams permit SSH to exit.
        subprocess.Popen([sys.executable, '-c', SCRIPT, 'worker', str(directory), operation,
                          str(request.get('ttl', 0))], stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL, start_new_session=True, close_fds=True)
        return {'status': 'starting'}
    if not directory.is_dir():
        return {'status': 'unknown'}
    if operation == 'status':
        return status(directory, request)
    with (directory / 'lock').open('a') as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        current = status(directory, request)
        if operation == 'cancel':
            if current['status'] in ('starting', 'running', 'unknown'):
                (directory / 'cancel').touch()
                return {'status': 'cancel_requested'}
            return current
        if operation == 'input':
            command_id = identifier(request['commandId'])
            stream = directory / command_id
            if (read(directory / 'kind') != 'shell' or read(directory / 'pending') != command_id or
                    (directory / 'cancel').exists() or not current.get('inputReady')):
                return {'status': 'input_unavailable'}
            marker = stream / ('input-' + identifier(request['inputId']))
            try:
                marker.touch(exist_ok=False)
            except FileExistsError:
                return {'status': 'unknown'}
            if request.get('endInput'):
                (stream / 'input_eof').touch()
                return {'status': 'input_ended'}
            try:
                fd = os.open(str(stream / 'stdin'), os.O_WRONLY | os.O_NONBLOCK)
                try:
                    data = request['input'].encode('utf-8')
                    count = os.write(fd, data)
                finally:
                    os.close(fd)
            except (BlockingIOError, BrokenPipeError, OSError):
                return {'status': 'input_unavailable'}
            return {'status': 'input_sent' if count == len(data) else 'unknown'}
        if operation == 'submit':
            if read(directory / 'kind') != 'shell' or (directory / 'cancel').exists():
                return {'status': 'closed'}
            command_id = identifier(request['commandId'])
            command_dir = directory / command_id
            if command_dir.exists():
                return status(directory, request)
            state = status(directory, {'stdoutOffset': 0, 'stderrOffset': 0})
            if state['status'] != 'running':
                return state
            previous = read(directory / 'pending')
            if previous and not (directory / previous / 'exit').exists():
                return {'status': 'busy'}
            command_dir.mkdir(mode=0o700)
            write(command_dir / 'command', request['command'])
            if request.get('interactive'):
                os.mkfifo(str(command_dir / 'stdin'), 0o600)
            write(directory / 'pending', command_id)
            return {'status': 'submitted'}
    raise ValueError('unsupported operation')


if sys.argv[1] == 'worker':
    worker(pathlib.Path(sys.argv[2]), sys.argv[3], float(sys.argv[4]))
else:
    SCRIPT = base64.b64decode(sys.argv[1]).decode()
    print(json.dumps(main(json.loads(base64.b64decode(sys.argv[2])))))

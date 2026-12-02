"""Holds one interactive ssh session; every 60 s checks that a command round-trips within 30 s."""
import os, pty, re, select, sys, time

host = sys.argv[1]
PROMPT = re.compile(rb"@poc-sshd.*\$ $")


def now():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


def log(msg):
    print(f"{now()} {host} {msg}", flush=True)


def wait_for(fd, pattern, timeout):
    buf, end = b"", time.time() + timeout
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.5)
        if r:
            try:
                chunk = os.read(fd, 65536)
            except OSError:
                return None, "eof"
            if not chunk:
                return None, "eof"
            buf = (buf + chunk)[-65536:]
            if pattern.search(buf):
                return buf, "ok"
    return buf, "timeout"


session = 0
while True:
    session += 1
    t0 = time.monotonic()
    pid, fd = pty.fork()
    if pid == 0:
        os.execvp("ssh", ["ssh", "-F", "/work/ssh_config", "-tt", host])
    _, st = wait_for(fd, PROMPT, 60)
    log(f"session={session} start prompt={st} after={time.monotonic() - t0:.2f}s")
    n, worst = 0, 0.0
    while st == "ok":
        time.sleep(60)
        n += 1
        ts = time.monotonic()
        os.write(fd, f"echo $(({n}*2))-tick\n".encode())
        _, st = wait_for(fd, re.compile(f"[\r\n]{n * 2}-tick".encode()), 30)
        rtt = time.monotonic() - ts
        worst = max(worst, rtt)
        if st != "ok":
            log(f"session={session} tick={n} {st.upper()} rtt={rtt:.2f}s")
        elif n % 60 == 0:
            log(f"session={session} tick={n} ok worst_rtt={worst:.3f}s")
    try:
        os.kill(pid, 9)
    except ProcessLookupError:
        pass
    _, status = os.waitpid(pid, 0)
    log(f"session={session} ENDED ticks={n} ssh_exit={os.waitstatus_to_exitcode(status)}; restarting in 10s")
    time.sleep(10)

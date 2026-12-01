"""Runs ssh -tt in a pty: time to first prompt, then checks stty size before and after a resize."""
import fcntl, os, pty, re, select, struct, sys, termios, time

PROMPT = re.compile(rb"@poc-sshd.*\$ $")


def set_size(fd, rows, cols):
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))


def read_until(fd, pattern, timeout=30):
    buf, end = b"", time.time() + timeout
    while time.time() < end:
        r, _, _ = select.select([fd], [], [], 0.2)
        if r:
            try:
                chunk = os.read(fd, 65536)
            except OSError:
                break
            if not chunk:
                break
            buf += chunk
            if pattern.search(buf.split(b"\n")[-1] if pattern is PROMPT else buf):
                return buf
    raise TimeoutError(buf[-300:])


def main():
    hold = float(os.environ.get("HOLD", "0"))
    t0 = time.monotonic()
    pid, fd = pty.fork()
    if pid == 0:
        set_size(0, 40, 120)
        os.execvp(sys.argv[1], sys.argv[1:])
    read_until(fd, PROMPT)
    t_prompt = time.monotonic() - t0
    os.write(fd, b"stty size; echo M1\n")
    before = re.search(rb"(\d+ \d+)\r?\nM1", read_until(fd, re.compile(rb"\d+ \d+\r?\nM1"))).group(1)
    set_size(fd, 50, 200)
    time.sleep(0.3)
    os.write(fd, b"stty size; echo M2\n")
    after = re.search(rb"(\d+ \d+)\r?\nM2", read_until(fd, re.compile(rb"\d+ \d+\r?\nM2"))).group(1)
    if hold:
        os.write(fd, b"echo HOLDING\n")
        read_until(fd, re.compile(rb"HOLDING\r?\n"))
        time.sleep(hold)
    os.write(fd, b"exit 7\n")
    _, status = os.waitpid(pid, 0)
    print(f"first_prompt_s={t_prompt:.3f} size_before={before.decode()} size_after_resize={after.decode()} exit={os.waitstatus_to_exitcode(status)}")


main()

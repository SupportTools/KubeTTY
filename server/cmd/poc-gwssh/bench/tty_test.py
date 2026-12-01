import fcntl, os, pty, re, select, struct, sys, termios, time

cfg = sys.argv[1]
host = sys.argv[2] if len(sys.argv) > 2 else "poc"
PROMPT = re.compile(rb"@poc-gwssh[^\n]*\$ ")

def setsize(fd, rows, cols):
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", rows, cols, 0, 0))

def read_until(fd, pat, timeout):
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
            m = pat.search(buf)
            if m:
                return buf, True
    return buf, False

t0 = time.time()
pid, fd = pty.fork()
if pid == 0:
    os.environ["TERM"] = "xterm-256color"; os.execvp("ssh", ["ssh", "-F", cfg, "-tt", host])
setsize(fd, 40, 120)
buf, ok = read_until(fd, PROMPT, 30)
t_prompt = time.time() - t0
print(f"first_prompt_s={t_prompt:.3f} found={ok}")

def ask(cmd, pat):
    os.write(fd, cmd.encode() + b"\r")
    out, ok = read_until(fd, pat, 10)
    return out, ok

pat = re.compile(rb"SZ=\d+ \d+ C=\d+ L=\d+ T=\S+ END")
out, ok = ask('echo "SZ=$(stty size) C=$(tput cols) L=$(tput lines) T=$TERM END"', pat)
print("initial 40x120:", pat.findall(out))
setsize(fd, 50, 200)
os.kill(pid, 28)
time.sleep(0.5)
out, ok = ask('echo "SZ=$(stty size) C=$(tput cols) L=$(tput lines) T=$TERM END"', pat)
print("after resize 50x200:", pat.findall(out))
os.write(fd, b"sleep 30\r")
time.sleep(1)
os.write(fd, b"\x03")
out, ok = ask("echo rc=$?", re.compile(rb"rc=\d+"))
print("ctrl-c:", re.findall(rb"rc=\d+", out))
os.write(fd, b"exit 7\r")
_, status = os.waitpid(pid, 0)
print("ssh exit:", os.waitstatus_to_exitcode(status))

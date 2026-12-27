package com.riaddeveloper.aixfy;

import android.content.Context;

import java.io.File;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.nio.ByteBuffer;
import java.nio.CharBuffer;
import java.nio.charset.CharsetDecoder;
import java.nio.charset.CodingErrorAction;
import java.nio.charset.StandardCharsets;
import java.util.Map;

/**
 * One real shell session for the editor terminal panel: bash on a
 * PTY, inside the app.
 *
 * <p>How it works: the PTY relay ({@code libaixfy_pty.so}, see
 * aixfy-pty/pty_runner.c) forks bash ({@code libaixfy_bash.so})
 * on a pseudo-terminal and relays bytes between its own
 * stdin/stdout and the PTY master. All three binaries ship as
 * native libraries because Android 10+ only lets an app exec
 * from nativeLibraryDir; their shared-library closure lives in
 * {@code <filesDir>/usr/lib/terminal} (TermuxSetup) and goes
 * first on LD_LIBRARY_PATH. Busybox applets (ls, cat, grep, sed,
 * find, tar, vi, wget, ...) cannot be exec'd from the prefix
 * either, so the rcfile defines them as shell functions calling
 * {@code libaixfy_busybox.so <applet>} — they work in pipes and
 * subshells exactly like real commands. {@code aixfy} and
 * {@code git} are functions too (git is the CLI's own pure-Go
 * {@code aixfy git}).
 *
 * <p>Safety: package-manager / OS-install commands (apt, pkg,
 * dpkg, pip, su, mount, mkfs, reboot, ...) are shell functions
 * that refuse with a clear message. The app has no apt and no
 * root; letting a user half-install an OS into the prefix would
 * break the tool tree the builds depend on. Everything else —
 * any shell command, pipes, redirection, background jobs, Ctrl+C
 * — works like Termux.
 *
 * <p>Output is streamed as decoded text chunks on a reader
 * thread; the listener posts to the UI. Input is written raw, so
 * the panel can send whole lines, Ctrl+C (0x03), Tab (0x09) or
 * arrow keys exactly as a keyboard would.
 */
final class ShellSession {

    interface Listener {
        /** A chunk of terminal output (may contain ANSI codes). */
        void onOutput(String text);

        /** The shell exited; code is its exit status. */
        void onExit(int code);
    }

    /** Busybox applets exposed as shell functions. */
    private static final String[] APPLETS = {
            "ls", "cat", "cp", "mv", "rm", "mkdir", "rmdir", "touch",
            "chmod", "chown", "ln", "head", "tail", "wc", "sort",
            "uniq", "cut", "tr", "tee", "find", "grep", "egrep",
            "fgrep", "sed", "awk", "tar", "gzip", "gunzip", "zcat",
            "unzip", "diff", "cmp", "ps", "top", "killall", "pidof",
            "free", "df", "du", "date", "env", "printenv", "which",
            "whoami", "hostname", "id", "uname", "sleep", "seq",
            "yes", "basename", "dirname", "realpath", "readlink",
            "stat", "less", "more", "vi", "wget", "ping", "netstat",
            "ifconfig", "clear", "reset", "xargs", "expr", "md5sum",
            "sha1sum", "sha256sum", "base64", "hexdump", "od", "dd",
            "sync", "uptime", "timeout", "watch", "sh", "ash",
            "expand", "unexpand", "fold", "nl", "tac", "rev",
            "strings", "cksum", "sum", "install", "mktemp", "nohup",
            "setsid", "flock", "logger", "dmesg", "sysctl", "route",
            "arp", "traceroute", "nslookup", "ftpget", "ftpput",
            "httpd", "telnet", "nc", "socat", "openssl", "xxd",
            "bunzip2", "bzip2", "xz", "unxz", "lzma", "unlzma",
            "compress", "uncompress", "ar", "cpio", "rpm2cpio",
            "dos2unix", "unix2dos", "getopt", "logname", "users",
            "groups", "tty", "stty", "mesg", "wall", "write",
            "chroot", "nice", "renice", "ionice", "taskset",
            "readlink", "link", "unlink", "truncate", "fallocate",
            "blkid", "blockdev", "fdisk", "losetup", "mdev",
            "modinfo", "lsmod", "depmod", "swapon", "swapoff",
            "pivot_root", "switch_root", "run-parts", "start-stop-daemon",
            "crontab", "crond", "at", "batch", "ed", "ex", "patch",
            "bc", "dc", "factor", "cal", "nproc", "arch", "hostid",
            "domainname", "dnsdomainname", "nisdomainname",
            "ypdomainname", "vlock", "chvt", "deallocvt", "openvt",
            "kbd_mode", "dumpkmap", "loadkmap", "setkeycodes",
            "showkey", "resize", "fbset", "setfont", "setconsole",
            "conspy", "microcom", "rx", "tx", "script", "scriptreplay",
            "setsid", "cttyhack", "hush", "msh", "login", "passwd",
            "adduser", "addgroup", "deluser", "delgroup", "su",
    };

    /** Commands that refuse: OS/package installs and root tricks. */
    private static final String[] BLOCKED = {
            "apt", "apt-get", "apt-cache", "pkg", "dpkg", "pacman",
            "yum", "dnf", "pip", "pip3", "sudo", "mount", "umount",
            "mkfs", "reboot", "shutdown", "halt", "poweroff",
            "insmod", "modprobe", "rmmod", "proot", "proot-distro",
    };

    private final Context ctx;
    private final File workDir;
    private final Listener listener;
    private Process process;
    private OutputStream stdin;
    private volatile boolean closed;
    /** Guards process/stdin/outQueue against close() racing start. */
    private final Object lock = new Object();
    /**
     * Input waiting for the writer thread. Typing and paste go
     * through a queue so a full PTY buffer (a big paste while a
     * command is not reading) never blocks the UI thread.
     * Keystrokes typed before bash is up wait here too.
     */
    private final java.util.ArrayDeque<byte[]> outQueue =
            new java.util.ArrayDeque<>();
    private int queuedBytes;
    private boolean writerReady;
    private static final int MAX_QUEUED_BYTES = 1 << 20;
    /**
     * Terminal size in cells, measured by the panel. The relay
     * starts the PTY at this size; later changes go through
     * {@link #resize}. Guarded by {@link #lock}.
     */
    private int cols;
    private int rows;
    /** Size the running PTY was started at; -1 before spawn. */
    private int startedCols = -1;
    private int startedRows = -1;

    ShellSession(Context ctx, File workDir, Listener listener,
                 int cols, int rows) {
        this.ctx = ctx.getApplicationContext();
        this.workDir = workDir;
        this.listener = listener;
        this.cols = Math.max(2, cols);
        this.rows = Math.max(1, rows);
    }

    /**
     * Starts bash on a PTY in {@code workDir}. Runs setup (the
     * terminal closure copy) and the process spawn on a
     * background thread; output arrives via the listener.
     */
    void start() {
        new Thread(new Runnable() {
            @Override
            public void run() {
                writerLoop();
            }
        }, "aixfy-shell-writer").start();
        new Thread(new Runnable() {
            @Override
            public void run() {
                try {
                    startBlocking();
                } catch (Exception e) {
                    boolean report;
                    synchronized (lock) {
                        report = !closed;
                        closed = true;
                        lock.notifyAll();
                    }
                    if (report) {
                        listener.onOutput("\r\n[aixfy terminal could not start: "
                                + e.getMessage() + "]\r\n");
                        listener.onExit(1);
                    }
                }
            }
        }, "aixfy-shell-start").start();
    }

    private void startBlocking() throws IOException {
        TermuxSetup.installTerminalLibs(ctx, null);
        Map<String, String> env = TermuxSetup.env(ctx);
        String pty = env.get("AIXFY_PTY");
        String bash = env.get("AIXFY_BASH");
        if (pty == null || bash == null
                || !new File(pty).canExecute()
                || !new File(bash).canExecute()) {
            throw new IOException("terminal binaries missing from the app "
                    + "(reinstall Aixfy)");
        }
        File rc = writeRcFile(env);
        ProcessBuilder pb = new ProcessBuilder(
                pty, bash, "--rcfile", rc.getAbsolutePath(), "-i");
        if (workDir != null && workDir.isDirectory()) {
            pb.directory(workDir);
        }
        Map<String, String> penv = pb.environment();
        penv.putAll(env);
        // The connected GitHub account rides into the shell so
        // `git push/pull/clone` and `aixfy git ...` in the
        // terminal use the same sign-in as the Git page. The
        // rcfile immediately captures these into unexported
        // variables and unsets the exported copies, so `env` /
        // `printenv` in the terminal never prints the token;
        // only the git/aixfy functions pass it, for that one run.
        penv.putAll(GitHubAccount.env(ctx));
        // No capture in the terminal: a refreshed token pair
        // must never print on screen. The CLI still refreshes
        // in-process so the command itself works.
        penv.remove("AIXFY_GIT_TOKEN_CAPTURE");
        // The terminal closure first, then the prefix libs.
        String prefixLib = new File(TermuxSetup.prefixDir(ctx), "lib")
                .getAbsolutePath();
        penv.put("LD_LIBRARY_PATH",
                TermuxSetup.terminalLibsDir(ctx).getAbsolutePath()
                        + ":" + prefixLib);
        penv.put("TERM", "xterm-256color");
        penv.put("LANG", "C.UTF-8");
        synchronized (lock) {
            // The panel's measured size, not a guess: bash
            // readline wraps at the PTY width, so a wrong width
            // makes every redraw land in the wrong place.
            penv.put("AIXFY_TERM_COLS", String.valueOf(cols));
            penv.put("AIXFY_TERM_ROWS", String.valueOf(rows));
            startedCols = cols;
            startedRows = rows;
        }
        File cli = CliBridge.cliBinary(ctx);
        if (cli != null) {
            penv.put("AIXFY_BIN", cli.getAbsolutePath());
        }
        synchronized (lock) {
            if (closed) {
                // close() arrived before startup finished: never
                // spawn a shell nobody owns.
                return;
            }
        }
        Process spawned = pb.start();
        synchronized (lock) {
            process = spawned;
            stdin = spawned.getOutputStream();
            if (cols != startedCols || rows != startedRows) {
                // The panel measured itself again while bash was
                // starting; correct the PTY before any typing
                // that was queued in the meantime.
                byte[] seq = resizeSequence(cols, rows)
                        .getBytes(StandardCharsets.UTF_8);
                outQueue.addFirst(seq);
                queuedBytes += seq.length;
                startedCols = cols;
                startedRows = rows;
            }
            if (closed) {
                // close() raced the spawn: kill it now, leak nothing.
                spawned.destroy();
                return;
            }
            writerReady = true;
            lock.notifyAll();
        }
        readLoop(spawned.getInputStream());
        int code;
        try {
            code = process.waitFor();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
            code = 1;
        }
        if (!closed) {
            listener.onExit(code);
        }
    }

    private void readLoop(InputStream in) {
        CharsetDecoder decoder = StandardCharsets.UTF_8.newDecoder()
                .onMalformedInput(CodingErrorAction.REPLACE)
                .onUnmappableCharacter(CodingErrorAction.REPLACE);
        byte[] buf = new byte[8192];
        ByteBuffer bytes = ByteBuffer.allocate(16384);
        CharBuffer chars = CharBuffer.allocate(8192);
        try {
            int n;
            while ((n = in.read(buf)) >= 0) {
                if (n == 0) {
                    continue;
                }
                // Keep the tail bytes of a UTF-8 character split
                // across reads: compact() carries them into the
                // next chunk instead of dropping them.
                bytes.put(buf, 0, n);
                bytes.flip();
                chars.clear();
                decoder.decode(bytes, chars, false);
                chars.flip();
                if (chars.hasRemaining()) {
                    listener.onOutput(chars.toString());
                }
                bytes.compact();
            }
        } catch (IOException ignored) {
            // Process ended; onExit follows from waitFor.
        }
    }

    /**
     * Writes raw text to the shell, exactly as typed. Never
     * blocks the caller: bytes queue for the writer thread.
     */
    void write(String text) {
        byte[] bytes = text.getBytes(StandardCharsets.UTF_8);
        synchronized (lock) {
            if (closed) {
                return;
            }
            if (queuedBytes > 0
                    && queuedBytes + bytes.length > MAX_QUEUED_BYTES) {
                return; // Shell is not reading; drop, never hang.
            }
            outQueue.addLast(bytes);
            queuedBytes += bytes.length;
            lock.notifyAll();
        }
    }

    /** Drains {@link #outQueue} into the relay's stdin. */
    private void writerLoop() {
        for (;;) {
            byte[] chunk;
            OutputStream out;
            synchronized (lock) {
                while (!closed && (outQueue.isEmpty() || !writerReady)) {
                    try {
                        lock.wait();
                    } catch (InterruptedException e) {
                        Thread.currentThread().interrupt();
                        return;
                    }
                }
                if (closed) {
                    return;
                }
                chunk = outQueue.pollFirst();
                queuedBytes -= chunk.length;
                out = stdin;
            }
            try {
                out.write(chunk);
                out.flush();
            } catch (IOException e) {
                // Shell already gone; onExit reports it. Drop
                // whatever was still queued behind it.
                synchronized (lock) {
                    outQueue.clear();
                    queuedBytes = 0;
                }
            }
        }
    }

    /** Ctrl+C: the PTY line discipline SIGINTs the foreground job. */
    void interrupt() {
        write("\u0003");
    }

    /**
     * The panel changed size (drag, rotation, keyboard). Before
     * bash is up this only records the size it will start at;
     * after that the relay intercepts the control sequence and
     * resizes the PTY, so bash gets SIGWINCH and redraws at the
     * real width. The sequence never reaches the shell.
     */
    void resize(int newCols, int newRows) {
        String seq;
        synchronized (lock) {
            newCols = Math.max(2, newCols);
            newRows = Math.max(1, newRows);
            if (closed || (newCols == cols && newRows == rows)) {
                return;
            }
            cols = newCols;
            rows = newRows;
            if (stdin == null) {
                return;
            }
            seq = resizeSequence(cols, rows);
            startedCols = cols;
            startedRows = rows;
        }
        write(seq);
    }

    private static String resizeSequence(int cols, int rows) {
        return "\u001b]aixfy-resize;" + cols + ";" + rows + "\u0007";
    }

    void close() {
        Process p;
        synchronized (lock) {
            closed = true;
            outQueue.clear();
            queuedBytes = 0;
            lock.notifyAll();
            p = process;
        }
        if (p != null) {
            p.destroy();
        }
    }

    boolean isAlive() {
        Process p = process;
        return p != null && p.isAlive();
    }

    /**
     * The rcfile every session sources: prompt, history, busybox
     * applet functions, aixfy/git functions, and the blocked
     * package-manager/OS commands. Written fresh each start so an
     * app update always ships the current version.
     */
    private File writeRcFile(Map<String, String> env) throws IOException {
        File dir = new File(ctx.getFilesDir(), ".aixfy-terminal");
        //noinspection ResultOfMethodCallIgnored
        dir.mkdirs();
        File rc = new File(dir, "rc.sh");
        StringBuilder sb = new StringBuilder();
        sb.append("# Aixfy terminal — generated, do not edit.\n");
        sb.append("export PS1='\\[\\e[38;5;141m\\]aixfy\\[\\e[0m\\] "
                + "\\[\\e[38;5;81m\\]\\w\\[\\e[0m\\] $ '\n");
        sb.append("export HISTFILE=\"$HOME/.bash_history\"\n");
        sb.append("export HISTSIZE=1000 HISTFILESIZE=2000\n");
        sb.append("shopt -s histappend checkwinsize 2>/dev/null\n");
        sb.append("alias ll='ls -la'\n");
        sb.append("alias la='ls -a'\n");
        sb.append("alias ..='cd ..'\n");
        sb.append("alias ...='cd ../..'\n");
        String busybox = env.get("AIXFY_BUSYBOX");
        if (busybox != null) {
            for (String applet : APPLETS) {
                if (isBlocked(applet)) {
                    continue;
                }
                sb.append(applet).append("() { \"")
                        .append(busybox).append("\" ").append(applet)
                        .append(" \"$@\"; }\n");
            }
        }
        // Capture the GitHub sign-in out of the exported
        // environment (see startBlocking): unexported variables
        // do not show in `env`/`printenv` and are not inherited
        // by other commands. Only git/aixfy runs receive them.
        sb.append("_aixfy_git_token=\"$AIXFY_GIT_TOKEN\"\n");
        sb.append("_aixfy_git_user=\"$AIXFY_GIT_USER\"\n");
        sb.append("_aixfy_git_name=\"$AIXFY_GIT_NAME\"\n");
        sb.append("_aixfy_git_email=\"$AIXFY_GIT_EMAIL\"\n");
        sb.append("_aixfy_git_refresh=\"$AIXFY_GIT_REFRESH_TOKEN\"\n");
        sb.append("_aixfy_git_expires=\"$AIXFY_GIT_TOKEN_EXPIRES\"\n");
        sb.append("unset AIXFY_GIT_TOKEN AIXFY_GIT_USER "
                + "AIXFY_GIT_NAME AIXFY_GIT_EMAIL "
                + "AIXFY_GIT_REFRESH_TOKEN AIXFY_GIT_TOKEN_EXPIRES\n");
        // Token scope: only `aixfy git ...` (and the git function
        // below, which calls it) receives the GitHub sign-in.
        // Every other aixfy command runs without it, so a build
        // script or plugin the CLI spawns never inherits it.
        // Global flags in front (-v, --dir X, ...) are skipped
        // when deciding, like CliBridge.commandWord.
        sb.append("aixfy() { local _a _skip=0; for _a in \"$@\"; do "
                + "if [ $_skip = 1 ]; then _skip=0; continue; fi; "
                + "case \"$_a\" in -v|--verbose|--color|--color=*) continue;; "
                + "--dir|--format) _skip=1; continue;; "
                + "--dir=*|--format=*) continue;; "
                + "git) AIXFY_GIT_TOKEN=\"$_aixfy_git_token\" "
                + "AIXFY_GIT_USER=\"$_aixfy_git_user\" "
                + "AIXFY_GIT_NAME=\"$_aixfy_git_name\" "
                + "AIXFY_GIT_EMAIL=\"$_aixfy_git_email\" "
                + "AIXFY_GIT_REFRESH_TOKEN=\"$_aixfy_git_refresh\" "
                + "AIXFY_GIT_TOKEN_EXPIRES=\"$_aixfy_git_expires\" "
                + "\"$AIXFY_BIN\" \"$@\"; return $?;; "
                + "-*) continue;; *) break;; esac; done; "
                + "\"$AIXFY_BIN\" \"$@\"; }\n");
        // `git login` prints the raw token for the app to capture;
        // in a terminal that would put it on screen. Point at the
        // app's connect screen instead.
        sb.append("git() { if [ \"$1\" = login ]; then "
                + "echo \"Connect GitHub from the app instead: "
                + "open the Git page and tap Connect GitHub "
                + "account.\" >&2; return 1; fi; "
                + "aixfy git \"$@\"; }\n");
        for (String cmd : BLOCKED) {
            sb.append(cmd).append("() { echo \"")
                    .append(cmd)
                    .append(": blocked in the Aixfy terminal — package/OS "
                            + "installs would break the app. Everything "
                            + "else works: ls, grep, git, aixfy build, "
                            + "...\" >&2; return 1; }\n");
        }
        sb.append("su() { echo \"su: no root in the Aixfy terminal.\" "
                + ">&2; return 1; }\n");
        sb.append("echo \"Aixfy terminal — bash + busybox + aixfy. "
                + "Type 'aixfy help' or 'ls'.\"\n");
        FileOutputStream out = new FileOutputStream(rc);
        try {
            out.write(sb.toString().getBytes(StandardCharsets.UTF_8));
        } finally {
            out.close();
        }
        return rc;
    }

    private static boolean isBlocked(String applet) {
        for (String b : BLOCKED) {
            if (b.equals(applet)) {
                return true;
            }
        }
        return "su".equals(applet);
    }
}

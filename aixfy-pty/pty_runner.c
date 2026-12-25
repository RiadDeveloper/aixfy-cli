/*
 * aixfy-pty — PTY relay for the editor terminal panel.
 *
 * Usage: aixfy-pty <program> [args...]
 *
 * Forks <program> on a fresh pseudo-terminal (its controlling
 * terminal, stdin/stdout/stderr all the PTY slave) and relays
 * bytes between this process's stdin/stdout and the PTY master
 * until the child exits, then exits with the child's status
 * (128+signal when killed).
 *
 * Why a helper at all: Java's ProcessBuilder gives pipes, never
 * a TTY. Without a TTY bash has no job control, no readline, no
 * prompt, and Ctrl+C cannot interrupt a running command — the
 * "terminal" would be a log view. With a PTY the shell behaves
 * exactly like Termux: prompt, history, tab completion, Ctrl+C
 * (the panel writes 0x03), colours, `top`/`vi`-style full-screen
 * programs at least start (the panel renders ANSI colours and
 * strips cursor moves; it is not a full VT emulator).
 *
 * Window size comes from AIXFY_TERM_COLS / AIXFY_TERM_ROWS when
 * set (the panel measures itself), else 80x24.
 *
 * Ships as lib/arm64-v8a/libaixfy_pty.so in the APK (Android 10+
 * only lets an app exec from nativeLibraryDir), built by
 * scripts/build-pty.sh with the NDK clang, min API 24.
 */
#define _GNU_SOURCE
#include <errno.h>
#include <fcntl.h>
#include <signal.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/ioctl.h>
#include <sys/select.h>
#include <sys/types.h>
#include <sys/wait.h>
#include <termios.h>
#include <unistd.h>

static int env_int(const char *name, int fallback) {
    const char *v = getenv(name);
    if (!v || !*v) return fallback;
    char *end = NULL;
    long n = strtol(v, &end, 10);
    if (end == v || n < 1 || n > 1000) return fallback;
    return (int)n;
}

int main(int argc, char **argv) {
    if (argc < 2) {
        fprintf(stderr, "usage: aixfy-pty <program> [args...]\n");
        return 2;
    }

    int master = posix_openpt(O_RDWR | O_NOCTTY);
    if (master < 0) {
        perror("posix_openpt");
        return 1;
    }
    if (grantpt(master) != 0 || unlockpt(master) != 0) {
        perror("grantpt/unlockpt");
        return 1;
    }
    const char *slave_name = ptsname(master);
    if (!slave_name) {
        perror("ptsname");
        return 1;
    }

    struct winsize ws;
    memset(&ws, 0, sizeof(ws));
    ws.ws_col = (unsigned short)env_int("AIXFY_TERM_COLS", 80);
    ws.ws_row = (unsigned short)env_int("AIXFY_TERM_ROWS", 24);
    ioctl(master, TIOCSWINSZ, &ws);

    pid_t pid = fork();
    if (pid < 0) {
        perror("fork");
        return 1;
    }
    if (pid == 0) {
        /* Child: new session, PTY slave as controlling terminal. */
        close(master);
        if (setsid() < 0) _exit(127);
        int slave = open(slave_name, O_RDWR);
        if (slave < 0) _exit(127);
        ioctl(slave, TIOCSCTTY, 0);
        dup2(slave, STDIN_FILENO);
        dup2(slave, STDOUT_FILENO);
        dup2(slave, STDERR_FILENO);
        if (slave > STDERR_FILENO) close(slave);
        signal(SIGINT, SIG_DFL);
        signal(SIGQUIT, SIG_DFL);
        signal(SIGTSTP, SIG_DFL);
        signal(SIGPIPE, SIG_DFL);
        execvp(argv[1], &argv[1]);
        fprintf(stderr, "aixfy-pty: cannot exec %s: %s\n",
                argv[1], strerror(errno));
        _exit(127);
    }

    /* Parent: relay stdin -> master, master -> stdout. */
    signal(SIGPIPE, SIG_IGN);
    int stdin_open = 1;
    char buf[8192];
    for (;;) {
        fd_set rfds;
        FD_ZERO(&rfds);
        FD_SET(master, &rfds);
        int maxfd = master;
        if (stdin_open) {
            FD_SET(STDIN_FILENO, &rfds);
            if (STDIN_FILENO > maxfd) maxfd = STDIN_FILENO;
        }
        int ready = select(maxfd + 1, &rfds, NULL, NULL, NULL);
        if (ready < 0) {
            if (errno == EINTR) continue;
            break;
        }
        if (stdin_open && FD_ISSET(STDIN_FILENO, &rfds)) {
            ssize_t n = read(STDIN_FILENO, buf, sizeof(buf));
            if (n > 0) {
                ssize_t off = 0;
                while (off < n) {
                    ssize_t w = write(master, buf + off, (size_t)(n - off));
                    if (w < 0) {
                        if (errno == EINTR) continue;
                        break;
                    }
                    off += w;
                }
            } else if (n == 0) {
                /* Panel closed its side: hang up the session. */
                stdin_open = 0;
                kill(pid, SIGHUP);
            }
        }
        if (FD_ISSET(master, &rfds)) {
            ssize_t n = read(master, buf, sizeof(buf));
            if (n > 0) {
                ssize_t off = 0;
                while (off < n) {
                    ssize_t w = write(STDOUT_FILENO, buf + off,
                                      (size_t)(n - off));
                    if (w < 0) {
                        if (errno == EINTR) continue;
                        break;
                    }
                    off += w;
                }
            } else {
                break; /* EIO/EOF: child exited, PTY drained. */
            }
        }
    }

    close(master);
    int status = 0;
    while (waitpid(pid, &status, 0) < 0) {
        if (errno != EINTR) break;
    }
    if (WIFEXITED(status)) return WEXITSTATUS(status);
    if (WIFSIGNALED(status)) return 128 + WTERMSIG(status);
    return 1;
}

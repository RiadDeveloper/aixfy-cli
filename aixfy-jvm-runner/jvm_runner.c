/* aixfy-jvm-runner — tiny native `java` launcher for Android.
 *
 * Takes argv shaped like the `java` launcher, dlopens the bundled
 * OpenJDK's libjvm.so, creates a JVM in-process with
 * JNI_CreateJavaVM, invokes the main class, exits with its code.
 * See README.md in this directory for the full contract and the
 * honest on-device limits.
 *
 * Forms:
 *   aixfy-jvm-runner -version | --version
 *   aixfy-jvm-runner -cp <cp> <MainClass> [args...]
 *   aixfy-jvm-runner -jar <jar> [args...]
 *   aixfy-jvm-runner --javac @<argsfile> [args...]
 * JVM flags (-D..., -X..., --add-opens/--add-exports/
 * --add-modules/--add-reads, -ea/-da, -server/-client) before
 * the main class are passed through to the JVM as options.
 * Anything after the main class is a program argument, verbatim
 * (including args starting with '-').
 *
 * Exit codes: the main class's System.exit code when it calls
 * System.exit (the JVM exits the process directly); 0 when main
 * returns normally; 1 on runner errors and on uncaught
 * exceptions (after printing the stack trace, like `java`).
 */
#define _POSIX_C_SOURCE 200809L
#include <dlfcn.h>
#include <errno.h>
#include <jni.h>
#include <limits.h>
#include <malloc.h>
#include <stdarg.h>
#include <stdbool.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>
#include <zlib.h>

/* Cap on one manifest entry's claimed sizes in read_zip_entry.
 * This reader exists only for META-INF/MANIFEST.MF, which is a
 * few hundred bytes: a header claiming more is a corrupt or
 * hostile jar, and the old code malloc()ed the claimed size
 * (csize/usize) before reading a byte. Refuse anything over
 * this bound instead of trusting the header. */
#define MAX_MANIFEST_ENTRY_SIZE (1u << 20)

/* Heap pointer tagging opt-out (vivo Y33s / Android 13 abort).
 * Android 11+ tags native heap pointers in the top byte (scudo
 * TBI heap tagging) on devices whose kernel supports Top-Byte
 * Ignore, and bionic aborts the process when a tagged pointer is
 * freed after its tag was stripped ("Pointer tag for 0x... was
 * truncated"). The bundled OpenJDK's native code does exactly
 * that, so on a TBI-capable device every javac run aborts during
 * "Compiling sources", while the same APK builds fine on a device
 * whose kernel evidently does not tag (Galaxy A50, Android 11).
 * Disable heap tagging for this process before any JVM code runs:
 * mallopt(M_BIONIC_SET_HEAP_TAGGING_LEVEL,
 * M_HEAP_TAGGING_LEVEL_NONE). The NDK documents this mallopt as
 * callable at any time; on bionic older than API 31 it is a
 * harmless no-op (unknown mallopt options are ignored). This is
 * the same escape hatch as the manifest's
 * android:allowNativeHeapPointerTagging="false", applied in the
 * process that actually crashes — the manifest flag is applied by
 * the zygote to the app process, while this exec'd JVM child
 * re-initialises bionic on its own. */
#ifndef M_BIONIC_SET_HEAP_TAGGING_LEVEL
#define M_BIONIC_SET_HEAP_TAGGING_LEVEL (-204)
#endif
#ifndef M_HEAP_TAGGING_LEVEL_NONE
#define M_HEAP_TAGGING_LEVEL_NONE 0
#endif

static void disable_heap_pointer_tagging(void) {
    /* Look mallopt up at runtime: it only exists in bionic from
     * API 26, and the runner targets API 24 — a link-time
     * reference would break loading on Android 7.0/7.1. An
     * unknown mallopt option is ignored by bionic, so on
     * API < 31 this is a harmless no-op. */
    typedef int (*mallopt_fn)(int param, int value);
    mallopt_fn fn = (mallopt_fn)dlsym(RTLD_DEFAULT, "mallopt");
    if (fn) fn(M_BIONIC_SET_HEAP_TAGGING_LEVEL, M_HEAP_TAGGING_LEVEL_NONE);
}

static _Noreturn void die(const char *fmt, ...) {
    va_list ap;
    va_start(ap, fmt);
    fprintf(stderr, "aixfy-jvm-runner: ");
    vfprintf(stderr, fmt, ap);
    fprintf(stderr, "\n");
    va_end(ap);
    exit(1);
}

static char *xstrdup(const char *s) {
    char *d = strdup(s);
    if (!d) die("out of memory");
    return d;
}

/* Join dir + "/" + name into a fresh string. */
static char *join_path(const char *dir, const char *name) {
    size_t n = strlen(dir) + strlen(name) + 2;
    char *p = malloc(n);
    if (!p) die("out of memory");
    snprintf(p, n, "%s/%s", dir, name);
    return p;
}

static bool file_exists(const char *path) {
    struct stat st;
    return stat(path, &st) == 0;
}

/* dirname of path (fresh string, no trailing slash unless root). */
static char *dir_name(const char *path) {
    char *d = xstrdup(path);
    char *slash = strrchr(d, '/');
    if (!slash) {
        free(d);
        return xstrdup(".");
    }
    if (slash == d) slash[1] = '\0';
    else *slash = '\0';
    return d;
}

/* ---- JDK discovery ---- */

/* Resolve symlinks / make absolute, best effort. */
static char *real_path(const char *path) {
    char buf[PATH_MAX];
    if (realpath(path, buf)) return xstrdup(buf);
    return xstrdup(path);
}

/* The tool-tree root: the runner lives in <root>/tools/, so the
 * root is the parent of the runner's directory. Follows symlinks
 * on /proc/self/exe so a symlinked runner still resolves. */
static char *tool_root_from_exe(void) {
    char buf[PATH_MAX];
    ssize_t n = readlink("/proc/self/exe", buf, sizeof(buf) - 1);
    if (n <= 0) return NULL;
    buf[n] = '\0';
    char *exe = real_path(buf);
    char *dir = dir_name(exe);
    free(exe);
    char *root = dir_name(dir);
    free(dir);
    return root;
}

static char *find_jdk_home(void) {
    const char *env = getenv("AIXFY_JDK_HOME");
    if (env && *env) {
        char *h = real_path(env);
        if (file_exists(h)) return h;
        free(h);
        die("AIXFY_JDK_HOME=%s does not exist", env);
    }
    char *root = tool_root_from_exe();
    if (root) {
        char *jdk = join_path(root, "jdk");
        free(root);
        if (file_exists(jdk)) return jdk;
        free(jdk);
    }
    /* The Go side locates the tool tree through AIXFY_ANDROID_HOME
     * (Android, set by the app) or AIXFY_HOME — the runner must
     * agree: when it runs from the app's nativeLibraryDir, the
     * exe-relative jdk/ lookup above resolves to <lib>/jdk and
     * misses, so without these the runner dies with "no bundled
     * OpenJDK found" unless the app also sets AIXFY_JDK_HOME. */
    for (int i = 0; i < 2; i++) {
        env = getenv(i == 0 ? "AIXFY_ANDROID_HOME" : "AIXFY_HOME");
        if (env && *env) {
            char *base = real_path(env);
            char *h = join_path(base, "jdk");
            free(base);
            if (file_exists(h)) return h;
            free(h);
        }
    }
    env = getenv("JAVA_HOME");
    if (env && *env) {
        char *h = real_path(env);
        if (file_exists(h)) return h;
        free(h);
    }
    return NULL;
}

/* libjvm.so, trying the server layout first, then client, then
 * the desktop per-arch layout. */
static char *find_libjvm(const char *jdk) {
    static const char *rel[] = {
        "lib/server/libjvm.so",
        "lib/client/libjvm.so",
        "lib/amd64/server/libjvm.so",
        "lib/aarch64/server/libjvm.so",
        "lib/arm/server/libjvm.so",
        NULL,
    };
    for (int i = 0; rel[i]; i++) {
        char *p = join_path(jdk, rel[i]);
        if (file_exists(p)) return p;
        free(p);
    }
    return NULL;
}

/* ---- -version from the JDK release file ---- */

static void print_version(const char *jdk, bool to_stdout) {
    char *release = join_path(jdk, "release");
    char version[128] = "";
    char date[64] = "";
    char runtime[256] = "";
    FILE *f = fopen(release, "r");
    if (f) {
        char line[512];
        while (fgets(line, sizeof(line), f)) {
            char *eq = strchr(line, '=');
            if (!eq) continue;
            *eq = '\0';
            char *v = eq + 1;
            /* strip quotes and trailing newline */
            size_t len = strlen(v);
            while (len && (v[len-1] == '\n' || v[len-1] == '\r' || v[len-1] == '"' || v[len-1] == '\''))
                v[--len] = '\0';
            if (*v == '"') v++;
            if (strcmp(line, "JAVA_VERSION") == 0) snprintf(version, sizeof(version), "%s", v);
            else if (strcmp(line, "JAVA_VERSION_DATE") == 0) snprintf(date, sizeof(date), "%s", v);
            else if (strcmp(line, "JAVA_RUNTIME_VERSION") == 0) snprintf(runtime, sizeof(runtime), "%s", v);
        }
        fclose(f);
    }
    free(release);
    /* No fabricated defaults: a JDK without a readable release
     * file (or without JAVA_VERSION in it) is broken, and the
     * old 17.0.0/2025-01-01 stand-ins let version gates (R8 vs
     * java_version, the fingerprint JDK probe) pass against an
     * unknown JDK instead of failing loudly. The same holds for
     * the date and the runtime build: a release file without
     * them is incomplete, so fail here rather than printing a
     * date/build the JDK never had. */
    if (!*version) die("cannot read JAVA_VERSION from %s/release — the bundled OpenJDK is incomplete", jdk);
    if (!*date) die("cannot read JAVA_VERSION_DATE from %s/release — the bundled OpenJDK is incomplete", jdk);
    if (!*runtime) die("cannot read JAVA_RUNTIME_VERSION from %s/release — the bundled OpenJDK is incomplete", jdk);
    FILE *out = to_stdout ? stdout : stderr;
    fprintf(out, "openjdk version \"%s\" %s\n", version, date);
    fprintf(out, "OpenJDK Runtime Environment (build %s)\n", runtime);
    fprintf(out, "OpenJDK 64-Bit Server VM (build %s, mixed mode)\n", runtime);
}

/* ---- minimal ZIP reader for -jar (manifest Main-Class) ---- */

/* Little-endian readers: every ZIP field is LE. */
static uint16_t rd16(const unsigned char *p) {
    return (uint16_t)(p[0] | (p[1] << 8));
}
static uint32_t rd32(const unsigned char *p) {
    return (uint32_t)p[0] | ((uint32_t)p[1] << 8) |
           ((uint32_t)p[2] << 16) | ((uint32_t)p[3] << 24);
}
static uint64_t rd64(const unsigned char *p) {
    return (uint64_t)rd32(p) | ((uint64_t)rd32(p + 4) << 32);
}

/* Read one deflated/stored entry from a jar. Returns malloc'd
 * bytes (not NUL-terminated unless the entry is) or NULL.
 *
 * ZIP64: a jar with more than 64K entries, or any entry whose
 * sizes/offset exceed 32 bits, saturates the EOCD and central
 * fields at 0xFFFF/0xFFFFFFFF and carries the real values in the
 * ZIP64 end-of-central-directory record (PK\x06\x06, found via
 * the locator PK\x06\x07 just before the EOCD) and in the ZIP64
 * extra field (ID 0x0001) of the affected central entries. Both
 * are honoured here, so large jars read the same as small ones. */
static unsigned char *read_zip_entry(const char *jar, const char *want,
                                     size_t *out_len) {
    FILE *f = fopen(jar, "rb");
    if (!f) return NULL;
    /* End of central directory: last 64K, signature PK\x05\x06. */
    fseeko(f, 0, SEEK_END);
    off_t size = ftello(f);
    off_t scan = size > 65557 ? size - 65557 : 0;
    unsigned char *eocd = NULL;
    uint64_t cd_off = 0, cd_count = 0;
    off_t eocd_off = -1;
    unsigned char buf[65557];
    fseeko(f, scan, SEEK_SET);
    size_t n = fread(buf, 1, (size_t)(size - scan), f);
    for (long i = (long)n - 22; i >= 0; i--) {
        if (buf[i] == 'P' && buf[i+1] == 'K' && buf[i+2] == 5 && buf[i+3] == 6) {
            cd_count = rd16(buf + i + 10);
            cd_off = rd32(buf + i + 16);
            eocd = buf + i;
            eocd_off = scan + i;
            break;
        }
    }
    if (!eocd) { fclose(f); return NULL; }
    /* ZIP64 EOCD: when the 16/32-bit fields saturate, the real
     * count and offset live in the ZIP64 record. Its locator is
     * the 20 bytes immediately before the EOCD. */
    if (cd_count == 0xFFFF || cd_off == 0xFFFFFFFF) {
        unsigned char loc[20];
        if (eocd_off < 20) { fclose(f); return NULL; }
        fseeko(f, eocd_off - 20, SEEK_SET);
        if (fread(loc, 1, 20, f) != 20 ||
            !(loc[0] == 'P' && loc[1] == 'K' && loc[2] == 6 && loc[3] == 7)) {
            fclose(f);
            return NULL;
        }
        uint64_t z64_off = rd64(loc + 8);
        /* ZIP64 EOCD record: sig(4) size(8) ver-made(2)
         * ver-need(2) disk(4) cd-disk(4) entries-disk(8)
         * entries-total(8) cd-size(8) cd-offset(8). */
        unsigned char z64[56];
        fseeko(f, (off_t)z64_off, SEEK_SET);
        if (fread(z64, 1, 56, f) != 56 ||
            !(z64[0] == 'P' && z64[1] == 'K' && z64[2] == 6 && z64[3] == 6)) {
            fclose(f);
            return NULL;
        }
        cd_count = rd64(z64 + 32);
        cd_off = rd64(z64 + 48);
    }
    unsigned char *found = NULL;
    size_t found_len = 0;
    fseeko(f, (off_t)cd_off, SEEK_SET);
    for (uint64_t e = 0; e < cd_count; e++) {
        unsigned char hdr[46];
        if (fread(hdr, 1, 46, f) != 46) break;
        if (!(hdr[0] == 'P' && hdr[1] == 'K' && hdr[2] == 1 && hdr[3] == 2)) break;
        unsigned method = rd16(hdr + 10);
        uint64_t csize = rd32(hdr + 20);
        uint64_t usize = rd32(hdr + 24);
        unsigned nlen = rd16(hdr + 28);
        unsigned elen = rd16(hdr + 30);
        unsigned clen = rd16(hdr + 32);
        uint64_t lho = rd32(hdr + 42);
        char *name = malloc(nlen + 1);
        if (!name) break;
        if (fread(name, 1, nlen, f) != nlen) { free(name); break; }
        name[nlen] = '\0';
        /* ZIP64 extra field (ID 0x0001): values appear in the
         * fixed order uncompressed size, compressed size, local
         * header offset, disk start — only for the fields that
         * saturated at 0xFFFFFFFF in the central header. */
        unsigned char *extra = NULL;
        if (elen) {
            extra = malloc(elen);
            if (!extra) { free(name); break; }
            if (fread(extra, 1, elen, f) != elen) { free(extra); free(name); break; }
        }
        if (csize == 0xFFFFFFFF || usize == 0xFFFFFFFF || lho == 0xFFFFFFFF) {
            bool have_z64 = false;
            size_t p = 0;
            while (p + 4 <= elen) {
                unsigned id = rd16(extra + p);
                unsigned sz = rd16(extra + p + 2);
                if (p + 4 + sz > elen) break;
                if (id == 0x0001) {
                    size_t q = p + 4;
                    size_t end = p + 4 + sz;
                    if (usize == 0xFFFFFFFF && q + 8 <= end) { usize = rd64(extra + q); q += 8; }
                    if (csize == 0xFFFFFFFF && q + 8 <= end) { csize = rd64(extra + q); q += 8; }
                    if (lho == 0xFFFFFFFF && q + 8 <= end) { lho = rd64(extra + q); q += 8; }
                    /* A 4-byte disk-start value follows when
                     * its 16-bit field saturated; multi-disk
                     * archives are out of scope, so it is
                     * not read. */
                    have_z64 = true;
                    break;
                }
                p += 4 + sz;
            }
            if (!have_z64) { free(extra); free(name); break; }
        }
        free(extra);
        fseek(f, clen, SEEK_CUR);
        if (strcmp(name, want) == 0) {
            /* A header claiming a huge entry is refused, not
             * malloc()ed: see MAX_MANIFEST_ENTRY_SIZE above.
             * The manifest is tiny; anything over the cap is a
             * corrupt or hostile jar, and the entry is left
             * unread (the caller treats it as absent). */
            if (csize > MAX_MANIFEST_ENTRY_SIZE || usize > MAX_MANIFEST_ENTRY_SIZE) {
                free(name);
                break;
            }
            off_t save = ftello(f);
            fseeko(f, (off_t)lho, SEEK_SET);
            unsigned char lh[30];
            if (fread(lh, 1, 30, f) == 30) {
                unsigned ln = rd16(lh + 26);
                unsigned le = rd16(lh + 28);
                fseek(f, ln + le, SEEK_CUR);
                unsigned char *comp = malloc(csize ? (size_t)csize : 1);
                if (comp && fread(comp, 1, (size_t)csize, f) == (size_t)csize) {
                    if (method == 0) {
                        found = comp;
                        found_len = (size_t)csize;
                    } else if (method == 8 && csize <= 0xFFFFFFFFu && usize <= 0xFFFFFFFFu) {
                        /* zlib's uInt is 32-bit: an entry over
                         * 4 GB cannot inflate through this
                         * path, so it is left unread rather
                         * than silently truncated. The manifest
                         * this reader exists for is tiny. */
                        /* ZIP deflate is RAW deflate (RFC 1951),
                         * not zlib-wrapped — uncompress() expects
                         * a zlib header and fails with Z_DATA_ERROR
                         * on every entry. Use inflate with a
                         * negative windowBits for raw deflate. */
                        unsigned char *plain = malloc(usize ? usize : 1);
                        if (plain) {
                            z_stream zs;
                            memset(&zs, 0, sizeof(zs));
                            zs.next_in = comp;
                            zs.avail_in = (uInt)csize;
                            zs.next_out = plain;
                            zs.avail_out = (uInt)usize;
                            /* inflateEnd only on a stream whose
                             * init succeeded: calling it on a
                             * failed init is undefined (the
                             * memset above only makes it
                             * accidentally harmless). */
                            if (inflateInit2(&zs, -MAX_WBITS) == Z_OK) {
                                if (inflate(&zs, Z_FINISH) == Z_STREAM_END) {
                                    found = plain;
                                    found_len = usize;
                                } else free(plain);
                                inflateEnd(&zs);
                            } else free(plain);
                        }
                        free(comp);
                    } else free(comp);
                } else free(comp);
            }
            fseeko(f, save, SEEK_SET);
            free(name);
            break;
        }
        free(name);
    }
    fclose(f);
    if (found) *out_len = found_len;
    return found;
}

/* Main-Class from META-INF/MANIFEST.MF (handles the continuation
 * lines the manifest format allows, though no Main-Class needs one). */
static char *jar_main_class(const char *jar) {
    size_t len = 0;
    unsigned char *mf = read_zip_entry(jar, "META-INF/MANIFEST.MF", &len);
    if (!mf) return NULL;
    char *text = malloc(len + 1);
    if (!text) die("out of memory");
    memcpy(text, mf, len);
    text[len] = '\0';
    free(mf);
    char *main = NULL;
    char *save = NULL;
    for (char *line = strtok_r(text, "\n", &save); line; line = strtok_r(NULL, "\n", &save)) {
        size_t l = strlen(line);
        if (l && line[l-1] == '\r') line[--l] = '\0';
        if (strncmp(line, "Main-Class:", 11) == 0) {
            char *v = line + 11;
            while (*v == ' ' || *v == '\t') v++;
            main = xstrdup(v);
            /* Continuation lines: a following line starting with
             * a single space is appended to the value (minus the
             * space) — the manifest format wraps values longer
             * than 72 bytes this way. */
            for (char *cont = strtok_r(NULL, "\n", &save); cont; cont = strtok_r(NULL, "\n", &save)) {
                size_t cl = strlen(cont);
                if (cl && cont[cl-1] == '\r') cont[--cl] = '\0';
                if (cl == 0 || cont[0] != ' ') break;
                size_t old = strlen(main);
                char *nm = realloc(main, old + cl);
                if (!nm) die("out of memory");
                main = nm;
                memcpy(main + old, cont + 1, cl - 1);
                main[old + cl - 1] = '\0';
            }
            break;
        }
    }
    free(text);
    return main;
}

/* ---- @argsfile expansion ---- */

/* Read an @file: one argument per line, surrounding double (or
 * single) quotes stripped with \" (and \\) unescaped inside,
 * blank lines skipped. A line starting with @ expands that file
 * in place (nested @files, like javac), capped at 8 deep so a
 * cyclic @file cannot recurse forever. (Mirrors what javac does
 * with @arg-files; the CLI writes one arg per line, double
 * quoting args with spaces and escaping inner quotes — see
 * writeArgsFile in build.go.) */
static char **expand_argfile_depth(const char *path, int *out_count, int depth) {
    FILE *f = fopen(path, "r");
    if (!f) die("cannot read argument file %s: %s", path, strerror(errno));
    char **args = NULL;
    int count = 0, cap = 0;
    char *line = NULL;
    size_t n = 0;
    ssize_t r;
    while ((r = getline(&line, &n, f)) != -1) {
        while (r > 0 && (line[r-1] == '\n' || line[r-1] == '\r')) line[--r] = '\0';
        /* Trailing spaces/tabs are not part of the argument:
         * without this, a quoted arg followed by trailing
         * whitespace (`"foo"  `) never matches its closing
         * quote below and the quotes survive into the arg. */
        while (r > 0 && (line[r-1] == ' ' || line[r-1] == '\t')) line[--r] = '\0';
        /* Leading spaces/tabs are not part of the argument either
         * (FIMP-27): real javac argfiles are whitespace-separated,
         * so an indented line (`  -cp …`) used to reach javac.Main
         * verbatim with its leading spaces and be rejected. Trim
         * through `s`, never by advancing `line` itself — `line`
         * must stay the malloc'd pointer getline manages (see the
         * quote comment below). */
        char *s = line;
        while (*s == ' ' || *s == '\t') { s++; r--; }
        if (r == 0) continue;
        /* Nested @file: expand in place, like javac. Relative
         * paths resolve against the current directory. */
        if (s[0] == '@') {
            if (depth >= 8) die("argument file %s nests @files too deeply", path);
            int nc = 0;
            char **nested = expand_argfile_depth(s + 1, &nc, depth + 1);
            for (int k = 0; k < nc; k++) {
                if (count == cap) {
                    cap = cap ? cap * 2 : 16;
                    args = realloc(args, cap * sizeof(*args));
                    if (!args) die("out of memory");
                }
                args[count++] = nested[k];
            }
            free(nested);
            continue;
        }
        /* Strip surrounding quotes WITHOUT moving the getline
         * buffer: `line` must stay the malloc'd pointer getline
         * manages (the next getline() call reallocs it and
         * free() releases it). Advancing `line` itself used to
         * corrupt the heap on any quoted arg — e.g. a path with
         * a space, which writeArgsFile always quotes. */
        char quote = '\0';
        if (r >= 2 && (s[0] == '"' || s[0] == '\'') && s[r-1] == s[0]) {
            quote = s[0];
            s[r-1] = '\0';
            s++;
        }
        /* Unescape \" (and \\) inside a quoted arg — writeArgsFile
         * escapes inner double quotes exactly this way, and the
         * old code kept the backslash, corrupting the arg. */
        char *unesc = xstrdup(s);
        if (quote) {
            char *w = unesc;
            for (char *p = unesc; *p; p++) {
                if (*p == '\\' && (p[1] == quote || p[1] == '\\')) p++;
                *w++ = *p;
            }
            *w = '\0';
        }
        if (count == cap) {
            cap = cap ? cap * 2 : 16;
            args = realloc(args, cap * sizeof(*args));
            if (!args) die("out of memory");
        }
        args[count++] = unesc;
    }
    free(line);
    fclose(f);
    *out_count = count;
    return args;
}

static char **expand_argfile(const char *path, int *out_count) {
    return expand_argfile_depth(path, out_count, 0);
}

/* ---- JVM bootstrap ---- */

typedef jint (*CreateJavaVM_t)(JavaVM **, void **, void *);

static JavaVM *jvm;
static JNIEnv *env;

/* The --add-* options the `java` launcher accepts with a
 * space-separated value (--add-opens <value>), not just the
 * --opt=<value> form. One table serves both spellings: is_jvm_option
 * matches name + '=' below, is_jvm_option_with_value matches the
 * bare name. The two functions used to carry separate copies of
 * this list, which had already drifted once (the space form was
 * rejected outright before C-P2-18).
 */
static const char *add_option_names[] = {
    "--add-modules", "--add-opens", "--add-exports",
    "--add-reads", "--add-uses", "--patch-module", NULL,
};

/* Append one string to a growable array, doubling capacity. main
 * used to repeat this grow-and-append block at every call site
 * (JVM options and program args, both modes).
 */
static void push_str(char ***arr, int *n, int *cap, char *s) {
    if (*n == *cap) {
        *cap = *cap ? *cap * 2 : 16;
        char **na = realloc(*arr, (size_t)*cap * sizeof(**arr));
        if (!na) die("out of memory");
        *arr = na;
    }
    (*arr)[(*n)++] = s;
}

/* Does the arg look like a JVM option (before the main class)?
 * -D, -X, --add-*, -ea/-da, -server/-client, -classpath/-cp are
 * handled by the caller; this is the pass-through set. */
static bool is_jvm_option(const char *a) {
    static const char *prefixes[] = {
        "-D", "-X", "-ea", "-da",
        "-server", "-client", "--enable-preview", "-XX:", NULL,
    };
    for (int i = 0; prefixes[i]; i++) {
        size_t l = strlen(prefixes[i]);
        if (strncmp(a, prefixes[i], l) == 0) return true;
    }
    /* --add-* in --opt=value form only: the bare name is a
     * space-separated value (is_jvm_option_with_value), not a
     * complete option. */
    for (int i = 0; add_option_names[i]; i++) {
        size_t l = strlen(add_option_names[i]);
        if (strncmp(a, add_option_names[i], l) == 0 && a[l] == '=') return true;
    }
    return false;
}

/* Options the `java` launcher also accepts with a space-separated
 * value (--add-opens <value>), not just the --opt=<value> form.
 * The old code rejected the space form as an unsupported option,
 * even though real `java` accepts it. */
static bool is_jvm_option_with_value(const char *a) {
    for (int i = 0; add_option_names[i]; i++) {
        if (strcmp(a, add_option_names[i]) == 0) return true;
    }
    return false;
}

/* Prepend the JDK lib dirs to LD_LIBRARY_PATH and re-exec once,
 * so libjvm.so's own siblings (libjli, libjava, libandroid-shmem
 * from the Termux support dir) resolve at dlopen time. The re-exec
 * is guarded by the library path itself: when LD_LIBRARY_PATH
 * already starts with the three JDK dirs, the setup is genuinely
 * done and the runner proceeds. The old guard was a bare env flag
 * (AIXFY_JVM_RUNNER_LD_DONE) that any ambient environment could
 * set, silently skipping the setup — and the JVM then failed to
 * start with a confusing dlopen error. */
static void ensure_ld_path(const char *jdk) {
    const char *dirs[] = { "lib/server", "lib", "lib/termux", NULL };
    const char *old = getenv("LD_LIBRARY_PATH");
    /* Expected prefix, e.g. "<jdk>/lib/server:<jdk>/lib:<jdk>/lib/termux". */
    size_t need = 1;
    for (int i = 0; dirs[i]; i++) need += strlen(jdk) + strlen(dirs[i]) + 2;
    char *prefix = malloc(need);
    if (!prefix) return;
    prefix[0] = '\0';
    for (int i = 0; dirs[i]; i++) {
        if (prefix[0]) strcat(prefix, ":");
        strcat(prefix, jdk);
        strcat(prefix, "/");
        strcat(prefix, dirs[i]);
    }
    size_t plen = strlen(prefix);
    if (old && strncmp(old, prefix, plen) == 0 && (old[plen] == '\0' || old[plen] == ':')) {
        /* The JDK dirs are already first: the setup is done,
         * whether by our own re-exec or by the ambient env. */
        free(prefix);
        return;
    }
    size_t nlen = plen + 1;
    if (old && *old) nlen += strlen(old) + 1;
    char *np = malloc(nlen);
    if (!np) { free(prefix); return; }
    strcpy(np, prefix);
    if (old && *old) {
        strcat(np, ":");
        strcat(np, old);
    }
    free(prefix);
    setenv("LD_LIBRARY_PATH", np, 1);
    /* Re-exec with the same argv; /proc/self/exe keeps working. */
    extern char **environ;
    (void)environ;
    /* Build argv from the original command line via /proc/self/cmdline.
     * Read it in a loop: proc files report size 0, so fseek to the
     * end + ftell (the old sizing) always returned 0 and the re-exec
     * never happened — leaving the new LD_LIBRARY_PATH unset for
     * dlopen, which then could not resolve the Termux support libs
     * (libandroid-shmem et al.) on the phone. */
    FILE *f = fopen("/proc/self/cmdline", "r");
    if (!f) return;
    char **argv = NULL;
    int argc = 0, cap = 0;
    char *buf = NULL;
    size_t len = 0, bcap = 0;
    for (;;) {
        if (len == bcap) {
            bcap = bcap ? bcap * 2 : 256;
            char *nb = realloc(buf, bcap);
            if (!nb) { free(buf); fclose(f); return; }
            buf = nb;
        }
        size_t r = fread(buf + len, 1, bcap - len, f);
        if (r == 0) break;
        len += r;
    }
    fclose(f);
    if (!buf || len == 0) { free(buf); return; }
    {
        char *p = buf, *end = buf + len;
        while (p < end) {
            if (argc == cap) {
                cap = cap ? cap * 2 : 16;
                argv = realloc(argv, (cap + 1) * sizeof(*argv));
                if (!argv) { free(buf); return; }
            }
            argv[argc++] = p;
            p += strlen(p) + 1;
        }
    }
    argv[argc] = NULL;
    char exe[PATH_MAX];
    ssize_t n = readlink("/proc/self/exe", exe, sizeof(exe) - 1);
    if (n <= 0) return;
    exe[n] = '\0';
    execv(exe, argv);
    /* If exec fails, continue in this process: dlopen may still
     * work if the loader finds the libs another way. */
}

/* java.io.tmpdir guarantee. The bundled Termux OpenJDK's default
 * tmpdir is compiled in as /data/data/com.termux/files/usr/tmp,
 * which does not exist inside the Aixfy app — any JVM reaching
 * for a temp file without an explicit pin dies with "java.io.tmpdir
 * is set to a directory that doesn't exist" (embedded Gradle on
 * the phone, 2026-12-17). The Go side pins -Djava.io.tmpdir and
 * sanitises TMPDIR, and the shell creates the app tmp dir, but
 * this runner is the last seam every JVM passes through, so it
 * injects the pin itself when argv carries none: $TMPDIR when it
 * is a writable directory, else <AIXFY_HOME>/temp, else
 * <HOME>/temp (created here). An explicit pin always wins. */
static bool mkdir_p(const char *path) {
    char *tmp = strdup(path);
    if (!tmp) return false;
    for (char *p = tmp + 1; *p; p++) {
        if (*p == '/') {
            *p = '\0';
            mkdir(tmp, 0755);
            *p = '/';
        }
    }
    bool ok = mkdir(tmp, 0755) == 0 || errno == EEXIST;
    free(tmp);
    struct stat st;
    return ok && stat(path, &st) == 0 && S_ISDIR(st.st_mode) &&
           access(path, W_OK) == 0;
}

static char *tmpdir_option(char **jvm_opts, int n_opts) {
    for (int i = 0; i < n_opts; i++) {
        if (strncmp(jvm_opts[i], "-Djava.io.tmpdir=", 17) == 0) return NULL;
    }
    const char *tmp = getenv("TMPDIR");
    char buf[PATH_MAX];
    const char *dir = NULL;
    if (tmp && *tmp && mkdir_p(tmp)) {
        dir = tmp;
    } else {
        const char *base = getenv("AIXFY_HOME");
        if (!base || !*base) base = getenv("HOME");
        if (base && *base &&
            snprintf(buf, sizeof(buf), "%s/temp", base) < (int)sizeof(buf) &&
            mkdir_p(buf)) {
            dir = buf;
        }
    }
    if (!dir) return NULL;
    size_t l = strlen(dir) + 32;
    char *opt = malloc(l);
    if (opt) snprintf(opt, l, "-Djava.io.tmpdir=%s", dir);
    return opt;
}

static void start_jvm(const char *jdk, const char *libjvm,
                      char **jvm_opts, int n_opts, const char *classpath) {
    ensure_ld_path(jdk);
    void *handle = dlopen(libjvm, RTLD_NOW | RTLD_GLOBAL);
    if (!handle) die("dlopen(%s) failed: %s", libjvm, dlerror());
    CreateJavaVM_t create = (CreateJavaVM_t)dlsym(handle, "JNI_CreateJavaVM");
    if (!create) die("dlsym(JNI_CreateJavaVM) failed: %s", dlerror());

    JavaVMOption *opts = calloc(n_opts + 4, sizeof(*opts));
    if (!opts) die("out of memory");
    int n = 0;
    /* The JDK home, so the JVM finds its own lib/modules and conf. */
    char *home_opt = NULL;
    {
        size_t l = strlen(jdk) + 32;
        home_opt = malloc(l);
        if (!home_opt) die("out of memory");
        snprintf(home_opt, l, "-Djava.home=%s", jdk);
        opts[n++].optionString = home_opt;
    }
    if (classpath) {
        size_t l = strlen(classpath) + 32;
        char *cp = malloc(l);
        if (!cp) die("out of memory");
        snprintf(cp, l, "-Djava.class.path=%s", classpath);
        opts[n++].optionString = cp;
    }
    char *tmp_opt = tmpdir_option(jvm_opts, n_opts);
    if (tmp_opt) opts[n++].optionString = tmp_opt;
    for (int i = 0; i < n_opts; i++) opts[n++].optionString = jvm_opts[i];

    JavaVMInitArgs args;
    args.version = JNI_VERSION_1_8;
    args.nOptions = n;
    args.options = opts;
    args.ignoreUnrecognized = JNI_FALSE;
    jint rc = create(&jvm, (void **)&env, &args);
    if (rc != JNI_OK) die("JNI_CreateJavaVM failed (code %d)", (int)rc);
}

static void check_exception(const char *what) {
    if (!(*env)->ExceptionCheck(env)) return;
    fprintf(stderr, "aixfy-jvm-runner: exception during %s:\n", what);
    (*env)->ExceptionDescribe(env);
    (*env)->ExceptionClear(env);
    exit(1);
}

/* Convert a dotted class name to the JNI slash form. */
static char *dotted_to_slash(const char *dotted) {
    char *s = xstrdup(dotted);
    for (char *p = s; *p; p++) if (*p == '.') *p = '/';
    return s;
}

/* Convert one argv string (UTF-8) to a Java string. NewStringUTF
 * cannot do this: it returns NULL with no exception for characters
 * outside the Basic Multilingual Plane (a raw 4-byte UTF-8 sequence,
 * e.g. emoji), and the old code then stored that NULL into the args
 * array silently — main received a null argument. Decode to UTF-16
 * and use NewString, which takes surrogate pairs properly;
 * genuinely malformed UTF-8 fails loudly instead of passing a null. */
static jstring new_java_string(const char *s) {
    /* Worst case: every byte becomes one UTF-16 unit, plus one
     * extra unit per 4-byte sequence (surrogate pair). */
    size_t n = strlen(s);
    jchar *u16 = malloc((n * 2 + 1) * sizeof(jchar));
    if (!u16) die("out of memory");
    size_t len = 0;
    const unsigned char *p = (const unsigned char *)s;
    while (*p) {
        unsigned long cp = 0;
        int adv = 1;
        if (*p < 0x80) { cp = *p; adv = 1; }
        else if ((*p & 0xE0) == 0xC0) { cp = *p & 0x1F; adv = 2; }
        else if ((*p & 0xF0) == 0xE0) { cp = *p & 0x0F; adv = 3; }
        else if ((*p & 0xF8) == 0xF0) { cp = *p & 0x07; adv = 4; }
        else { free(u16); die("argument is not valid UTF-8: %s", s); }
        for (int k = 1; k < adv; k++) {
            if ((p[k] & 0xC0) != 0x80) { free(u16); die("argument is not valid UTF-8: %s", s); }
            cp = (cp << 6) | (p[k] & 0x3F);
        }
        /* Reject overlong forms, surrogates and out-of-range code
         * points — they are not valid UTF-8 text. */
        if ((adv == 2 && cp < 0x80) || (adv == 3 && cp < 0x800) ||
            (adv == 4 && cp < 0x10000) || cp > 0x10FFFF ||
            (cp >= 0xD800 && cp <= 0xDFFF)) {
            free(u16);
            die("argument is not valid UTF-8: %s", s);
        }
        if (cp < 0x10000) {
            u16[len++] = (jchar)cp;
        } else {
            cp -= 0x10000;
            u16[len++] = (jchar)(0xD800 + (cp >> 10));
            u16[len++] = (jchar)(0xDC00 + (cp & 0x3FF));
        }
        p += adv;
    }
    jstring js = (*env)->NewString(env, u16, (jsize)len);
    free(u16);
    if (!js) {
        check_exception("building program arguments");
        die("could not build a Java string for argument: %s", s);
    }
    return js;
}

static int run_main(const char *main_class, char **prog_args, int n_prog) {
    char *slash = dotted_to_slash(main_class);
    jclass cls = (*env)->FindClass(env, slash);
    free(slash);
    if (!cls) check_exception("loading main class");
    jmethodID mid = (*env)->GetStaticMethodID(env, cls, "main", "([Ljava/lang/String;)V");
    if (!mid) check_exception("finding main(String[])");
    jclass str_cls = (*env)->FindClass(env, "java/lang/String");
    if (!str_cls) check_exception("loading java.lang.String");
    jobjectArray jargs = (*env)->NewObjectArray(env, n_prog, str_cls, NULL);
    if (!jargs) check_exception("building program arguments");
    for (int i = 0; i < n_prog; i++) {
        jstring s = new_java_string(prog_args[i]);
        (*env)->SetObjectArrayElement(env, jargs, i, s);
        (*env)->DeleteLocalRef(env, s);
    }
    (*env)->CallStaticVoidMethod(env, cls, mid, jargs);
    check_exception("running main");
    /* A main that called System.exit never returns here; a main
     * that returns normally exits 0 after the VM is destroyed. */
    (*jvm)->DestroyJavaVM(jvm);
    return 0;
}

int main(int argc, char **argv) {
    /* First thing: disable heap pointer tagging for this process
     * (see disable_heap_pointer_tagging above) — before any JVM
     * code runs, and before the re-exec in ensure_ld_path(), which
     * re-enters main() and runs this again. */
    disable_heap_pointer_tagging();
    bool javac_mode = false;
    int i = 1;
    if (argc > 1 && strcmp(argv[1], "--javac") == 0) {
        javac_mode = true;
        i = 2;
    }
    if (argc - i < 1) {
        fprintf(stderr, "usage: aixfy-jvm-runner [-version | -cp <cp> <MainClass> [args...] | -jar <jar> [args...] | --javac @<argsfile>]\n");
        return 1;
    }

    char *jdk = find_jdk_home();
    if (!jdk) die("no bundled OpenJDK found (set AIXFY_JDK_HOME, or ship jdk/ next to tools/)");

    /* -version / --version: no JVM needed. Real java accepts it
     * after JVM options too (java -Dfoo=bar -version prints the
     * version), so scan past leading JVM options and -cp values
     * before deciding — the old check only matched it as the first
     * token, and -Dfoo=bar -version fell through to
     * "unsupported java option: -version". The scan stops at the
     * first main class, -jar, or unsupported option, so -version
     * after those still means what the main loop says it means
     * (a program argument after -jar, an error otherwise). */
    if (!javac_mode) {
        int j = i;
        bool want_version = false;
        bool version_to_stdout = false;
        while (j < argc) {
            const char *a = argv[j];
            if (strcmp(a, "-version") == 0 || strcmp(a, "--version") == 0) {
                want_version = true;
                version_to_stdout = strcmp(a, "--version") == 0;
                break;
            }
            if (strcmp(a, "-cp") == 0 || strcmp(a, "-classpath") == 0) {
                j += 2;
                continue;
            }
            if (is_jvm_option_with_value(a)) {
                j += 2;
                continue;
            }
            if (is_jvm_option(a)) {
                j++;
                continue;
            }
            break;
        }
        if (want_version) {
            print_version(jdk, version_to_stdout);
            return 0;
        }
    }

    char *libjvm = find_libjvm(jdk);
    if (!libjvm) die("libjvm.so not found under %s", jdk);

    /* Collect JVM options, classpath, main class, program args. */
    char **jvm_opts = NULL;
    int n_opts = 0, cap_opts = 0;
    char *classpath = NULL;
    char *main_class = NULL;
    char *jar = NULL;
    char **prog_args = NULL;
    int n_prog = 0, cap_prog = 0;
    bool main_seen = false;

    /* In javac mode the whole argv after --javac is javac
     * arguments (with @file expansion); the main class is fixed. */
    if (javac_mode) {
        for (; i < argc; i++) {
            const char *a = argv[i];
            if (a[0] == '@') {
                int n = 0;
                char **exp = expand_argfile(a + 1, &n);
                for (int k = 0; k < n; k++) {
                    push_str(&prog_args, &n_prog, &cap_prog, exp[k]);
                }
                free(exp);
            } else {
                push_str(&prog_args, &n_prog, &cap_prog, (char *)a);
            }
        }
        /* javac's own --add-opens flags live in the args file as
         * compiler args (they are javac args, not JVM args);
         * the JVM only needs the compiler module resolved. */
        push_str(&jvm_opts, &n_opts, &cap_opts, "--add-modules=jdk.compiler");
        main_class = "com.sun.tools.javac.Main";
    } else {
        for (; i < argc; i++) {
            const char *a = argv[i];
            if (!main_seen) {
                if (strcmp(a, "-cp") == 0 || strcmp(a, "-classpath") == 0) {
                    if (i + 1 >= argc) die("%s needs a value", a);
                    classpath = argv[++i];
                    continue;
                }
                if (strcmp(a, "-jar") == 0) {
                    if (i + 1 >= argc) die("-jar needs a value");
                    jar = argv[++i];
                    main_seen = true;
                    continue;
                }
                if (is_jvm_option_with_value(a)) {
                    if (i + 1 >= argc) die("%s needs a value", a);
                    /* Join into one --opt=value string: JNI takes
                     * each JVM option as a single string, and a
                     * bare --add-opens is not a valid option. */
                    const char *val = argv[++i];
                    size_t need = strlen(a) + strlen(val) + 2;
                    char *joined = malloc(need);
                    if (!joined) die("out of memory");
                    snprintf(joined, need, "%s=%s", a, val);
                    push_str(&jvm_opts, &n_opts, &cap_opts, joined);
                    continue;
                }
                if (is_jvm_option(a)) {
                    push_str(&jvm_opts, &n_opts, &cap_opts, (char *)a);
                    continue;
                }
                if (a[0] == '-') die("unsupported java option: %s", a);
                main_class = (char *)a;
                main_seen = true;
                continue;
            }
            push_str(&prog_args, &n_prog, &cap_prog, (char *)a);
        }
        if (jar) {
            main_class = jar_main_class(jar);
            if (!main_class) die("no Main-Class in %s", jar);
            classpath = jar;
        }
        if (!main_class) die("no main class given");
    }

    start_jvm(jdk, libjvm, jvm_opts, n_opts, classpath);
    return run_main(main_class, prog_args, n_prog);
}

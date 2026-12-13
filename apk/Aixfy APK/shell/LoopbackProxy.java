package com.riaddeveloper.aixfy;

import android.content.Context;
import android.util.Log;

import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.SocketTimeoutException;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.List;
import java.util.Locale;
import java.util.concurrent.ArrayBlockingQueue;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadFactory;
import java.util.concurrent.ThreadPoolExecutor;
import java.util.concurrent.TimeUnit;

/**
 * Tiny loopback HTTP proxy (localhost only, no auth) that the CLI
 * needs for DNS on Android. Pure-Go binaries cannot resolve names:
 * they read {@code /etc/resolv.conf}, which does not exist on
 * Android, and fall back to {@code [::1]:53}. With
 * {@code HTTP_PROXY} set to this proxy, Go's resolver goes through
 * Android's own DNS instead -- the same fix as the Flutter app's
 * LocalProxy (aixfy-android commit 25a2ce1), reimplemented here in
 * plain Java.
 *
 * <p>Speaks the two shapes Maven/Gradle use: {@code CONNECT
 * host:port} for https (tunneled byte-for-byte) and absolute-form
 * requests ({@code GET http://host/path}) for plain http (forwarded
 * as an origin-form request with {@code Connection: close}, so the
 * response ends when the server closes). Chunked request bodies
 * are refused with 501 instead of being silently dropped.
 *
 * <p>Bounds, so a stuck or hostile client cannot wedge the app:
 * connect/read/idle timeouts on every socket, a bounded worker
 * pool, and a cap on the request head size. Headers are read
 * byte-by-byte from the raw stream — a buffered reader could
 * swallow the first TLS bytes of a CONNECT tunnel that arrived
 * in the same packet as the headers.
 *
 * <p>No per-process secret: the clients are Go's HTTP stack
 * (which would send Proxy-Authorization from a userinfo URL) and
 * JVM tools whose env-proxy parsing cannot be verified here;
 * a secret one of them ignores would break every download.
 * Loopback-only binding plus the bounds above are the mitigation.
 *
 * <p>Started from {@link MainActivity#onCreate} and re-validated
 * on every CLI run ({@link CliBridge#runCli}): the published URL
 * lives in SharedPreferences, which survives process death, so a
 * restored process must restart the proxy and republish instead
 * of handing the CLI a dead port. Best effort: if the socket
 * cannot bind, this logs and returns null and the CLI falls back
 * to direct DNS (which fails on Android -- there is no
 * resolv.conf fallback any more; first-run.sh, which wrote one,
 * is deleted).
 */
public final class LoopbackProxy {

    private static final String TAG = "LoopbackProxy";

    /** Upstream connect budget. */
    private static final int CONNECT_TIMEOUT_MS = 15_000;
    /** Waiting for the request head from a fresh client. */
    private static final int HEAD_TIMEOUT_MS = 30_000;
    /** Idle budget once a tunnel/response is flowing. */
    private static final int IDLE_TIMEOUT_MS = 120_000;
    /** Request line + headers cap. */
    private static final int MAX_HEAD_BYTES = 64 * 1024;
    private static final int MAX_HEAD_LINES = 200;
    /** Request body cap for plain-http forwarding. */
    private static final long MAX_BODY_BYTES = 64L * 1024 * 1024;

    private static volatile ServerSocket server;
    private static volatile Thread acceptThread;
    private static volatile String proxyUrl;

    /** Bounded workers: a connection flood queues, then is refused. */
    private static final ThreadPoolExecutor WORKERS = new ThreadPoolExecutor(
            4, 32, 60, TimeUnit.SECONDS,
            new ArrayBlockingQueue<Runnable>(64),
            new ThreadFactory() {
                @Override
                public Thread newThread(Runnable r) {
                    Thread t = new Thread(r, "aixfy-proxy-conn");
                    t.setDaemon(true);
                    return t;
                }
            });

    private LoopbackProxy() {
    }

    /**
     * Starts the proxy when it is not running (or its accept
     * thread died), publishes the URL, and returns it. A live
     * proxy is returned as-is. Null when it could not be started.
     */
    public static synchronized String startAndPublish(Context ctx) {
        ServerSocket current = server;
        Thread accept = acceptThread;
        if (proxyUrl != null && current != null && !current.isClosed()
                && accept != null && accept.isAlive()) {
            return proxyUrl;
        }
        // Dead or never started: clear the stale state first so a
        // failed restart never leaves a dead URL published as live.
        closeQuietly(current);
        server = null;
        acceptThread = null;
        proxyUrl = null;
        try {
            ServerSocket fresh = new ServerSocket(0, 50,
                    InetAddress.getByName("127.0.0.1"));
            server = fresh;
            proxyUrl = "http://127.0.0.1:" + fresh.getLocalPort();
            Thread t = new Thread(LoopbackProxy::acceptLoop, "aixfy-proxy");
            t.setDaemon(true);
            acceptThread = t;
            t.start();
            TermuxSetup.publishProxyUrl(ctx, proxyUrl);
            Log.i(TAG, "loopback proxy on " + proxyUrl);
        } catch (IOException e) {
            Log.w(TAG, "could not start loopback proxy", e);
            closeQuietly(server);
            server = null;
            acceptThread = null;
            proxyUrl = null;
        }
        return proxyUrl;
    }

    private static void acceptLoop() {
        ServerSocket mine = server;
        while (mine != null && !mine.isClosed()) {
            final Socket client;
            try {
                client = mine.accept();
            } catch (IOException e) {
                // Server closed (or died): clear the published
                // state so the next startAndPublish restarts
                // instead of trusting a dead port.
                synchronized (LoopbackProxy.class) {
                    if (server == mine) {
                        server = null;
                        acceptThread = null;
                        proxyUrl = null;
                    }
                }
                return;
            }
            try {
                WORKERS.execute(() -> handle(client));
            } catch (RejectedExecutionException e) {
                // Pool + queue full: refuse fast instead of
                // piling up unbounded threads.
                closeQuietly(client);
            }
        }
    }

    private static void handle(Socket client) {
        try {
            client.setSoTimeout(HEAD_TIMEOUT_MS);
            handleRequest(client);
        } catch (IOException ignored) {
            // Client went away or timed out; nothing to report.
        } finally {
            closeQuietly(client);
        }
    }

    private static void handleRequest(Socket client) throws IOException {
        InputStream in = client.getInputStream();
        OutputStream out = client.getOutputStream();
        List<String> head = readHead(in);
        if (head == null || head.isEmpty()) {
            return;
        }
        String[] parts = head.get(0).split(" ", 3);
        if (parts.length < 2) {
            writeSimple(out, "400 Bad Request");
            return;
        }
        String method = parts[0];
        String target = parts[1];

        // Headers, kept verbatim except the hop-by-hop ones and
        // the ones we set ourselves (Host, Content-Length): a
        // client-supplied duplicate must not smuggle a second
        // Host or a lying length upstream.
        StringBuilder headers = new StringBuilder();
        long contentLength = -1;
        boolean chunked = false;
        for (int i = 1; i < head.size(); i++) {
            String line = head.get(i);
            int colon = line.indexOf(':');
            if (colon <= 0) {
                continue; // malformed header line: drop it
            }
            String name = line.substring(0, colon).trim()
                    .toLowerCase(Locale.ROOT);
            String value = line.substring(colon + 1).trim();
            if (name.equals("proxy-connection")
                    || name.equals("proxy-authorization")
                    || name.equals("connection")
                    || name.equals("host")) {
                continue;
            }
            if (name.equals("content-length")) {
                try {
                    long parsed = Long.parseLong(value);
                    if (parsed < 0 || (contentLength >= 0
                            && parsed != contentLength)) {
                        writeSimple(out, "400 Bad Request");
                        return;
                    }
                    contentLength = parsed;
                } catch (NumberFormatException e) {
                    writeSimple(out, "400 Bad Request");
                    return;
                }
                continue; // re-emitted once, sanitised, below
            }
            if (name.equals("transfer-encoding")
                    && value.toLowerCase(Locale.ROOT).contains("chunked")) {
                chunked = true;
                continue;
            }
            if (value.indexOf('\r') >= 0 || value.indexOf('\n') >= 0) {
                continue;
            }
            headers.append(line).append("\r\n");
        }

        if ("CONNECT".equalsIgnoreCase(method)) {
            handleConnect(client, target, in, out);
            return;
        }
        if (chunked) {
            // Maven/Gradle do not send chunked request bodies
            // through here; refuse loudly instead of forwarding a
            // body-less request the server would misread.
            writeSimple(out, "501 Not Implemented");
            return;
        }
        if (contentLength > MAX_BODY_BYTES) {
            writeSimple(out, "413 Payload Too Large");
            return;
        }

        // Absolute-form http request: http://host[:port]/path
        if (!target.startsWith("http://")) {
            writeSimple(out, "400 Bad Request");
            return;
        }
        String rest = target.substring("http://".length());
        int slash = rest.indexOf('/');
        String authority = slash >= 0 ? rest.substring(0, slash) : rest;
        String path = slash >= 0 ? rest.substring(slash) : "/";
        if (!isSaneAuthority(authority) || path.indexOf(' ') >= 0) {
            writeSimple(out, "400 Bad Request");
            return;
        }
        Socket upstream = openUpstream(authority, 80);
        try {
            upstream.setSoTimeout(IDLE_TIMEOUT_MS);
            client.setSoTimeout(IDLE_TIMEOUT_MS);
            OutputStream up = upstream.getOutputStream();
            up.write((method + " " + path + " HTTP/1.1\r\n")
                    .getBytes(StandardCharsets.ISO_8859_1));
            up.write(("Host: " + authority + "\r\n")
                    .getBytes(StandardCharsets.ISO_8859_1));
            up.write(headers.toString().getBytes(StandardCharsets.ISO_8859_1));
            if (contentLength > 0) {
                up.write(("Content-Length: " + contentLength + "\r\n")
                        .getBytes(StandardCharsets.ISO_8859_1));
            }
            up.write("Connection: close\r\n\r\n"
                    .getBytes(StandardCharsets.ISO_8859_1));
            if (contentLength > 0) {
                copyN(in, up, contentLength);
            }
            up.flush();
            // Response until the server closes (Connection: close).
            copyAll(upstream.getInputStream(), out);
            out.flush();
        } finally {
            closeQuietly(upstream);
        }
    }

    /**
     * Reads the request line + headers, one byte at a time so no
     * tunnel bytes past the blank line are ever buffered away.
     * Returns null on EOF/timeout/oversize (caller just closes).
     */
    private static List<String> readHead(InputStream in) throws IOException {
        List<String> lines = new ArrayList<>();
        StringBuilder line = new StringBuilder();
        int total = 0;
        try {
            int b;
            while ((b = in.read()) != -1) {
                if (++total > MAX_HEAD_BYTES) {
                    return null;
                }
                if (b == '\n') {
                    String text = line.toString();
                    if (text.endsWith("\r")) {
                        text = text.substring(0, text.length() - 1);
                    }
                    line.setLength(0);
                    if (text.isEmpty()) {
                        return lines;
                    }
                    lines.add(text);
                    if (lines.size() > MAX_HEAD_LINES) {
                        return null;
                    }
                } else {
                    line.append((char) b);
                }
            }
        } catch (SocketTimeoutException e) {
            return null;
        }
        return lines.isEmpty() ? null : lines;
    }

    private static void handleConnect(Socket client, String target,
            InputStream in, OutputStream out) throws IOException {
        if (!isSaneAuthority(target)) {
            writeSimple(out, "400 Bad Request");
            return;
        }
        Socket upstream = openUpstream(target, 443);
        try {
            upstream.setSoTimeout(IDLE_TIMEOUT_MS);
            client.setSoTimeout(IDLE_TIMEOUT_MS);
            out.write("HTTP/1.1 200 Connection Established\r\n\r\n"
                    .getBytes(StandardCharsets.ISO_8859_1));
            out.flush();
            // Each direction shuts down its far side when it ends
            // (EOF or idle timeout), so neither pump can block
            // forever on a half-open connection.
            Thread up = pumpThread(in, upstream.getOutputStream(),
                    () -> shutdownOutputQuietly(upstream));
            Thread down = pumpThread(upstream.getInputStream(), out,
                    () -> shutdownOutputQuietly(client));
            up.join();
            down.join();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        } finally {
            closeQuietly(upstream);
        }
    }

    /** host or host:port with no userinfo, spaces or controls. */
    static boolean isSaneAuthority(String authority) {
        if (authority == null || authority.isEmpty()
                || authority.length() > 255) {
            return false;
        }
        for (int i = 0; i < authority.length(); i++) {
            char c = authority.charAt(i);
            if (c <= ' ' || c == '@' || c == '/' || c == '\\'
                    || c == '?' || c == '#') {
                return false;
            }
        }
        return true;
    }

    /** host or host:port (default 80 for http, 443 for CONNECT). */
    private static Socket openUpstream(String authority, int defaultPort)
            throws IOException {
        String host = authority;
        int port = defaultPort;
        int colon = authority.lastIndexOf(':');
        if (colon >= 0 && authority.indexOf(']') < colon) {
            host = authority.substring(0, colon);
            try {
                port = Integer.parseInt(authority.substring(colon + 1));
            } catch (NumberFormatException e) {
                throw new IOException("bad proxy target: " + authority);
            }
            if (port < 1 || port > 65535) {
                throw new IOException("bad proxy target: " + authority);
            }
        }
        if (host.startsWith("[") && host.endsWith("]")) {
            host = host.substring(1, host.length() - 1);
        }
        // Plain java.net resolves through Android's system DNS --
        // exactly what the pure-Go binary cannot do on its own.
        Socket socket = new Socket();
        socket.connect(new InetSocketAddress(host, port), CONNECT_TIMEOUT_MS);
        return socket;
    }

    private static Thread pumpThread(InputStream in, OutputStream out,
            Runnable onDone) {
        Thread t = new Thread(() -> {
            try {
                copyAll(in, out);
            } catch (IOException ignored) {
                // EOF, reset or idle timeout: the tunnel is done.
            } finally {
                try {
                    out.flush();
                } catch (IOException ignored) {
                }
                onDone.run();
            }
        });
        t.setDaemon(true);
        t.start();
        return t;
    }

    private static void copyAll(InputStream in, OutputStream out)
            throws IOException {
        byte[] buf = new byte[32 * 1024];
        int n;
        while ((n = in.read(buf)) != -1) {
            out.write(buf, 0, n);
            out.flush();
        }
    }

    /** Copies exactly n raw bytes (the request body). */
    private static void copyN(InputStream in, OutputStream out, long n)
            throws IOException {
        byte[] buf = new byte[8192];
        long left = n;
        while (left > 0) {
            int read = in.read(buf, 0, (int) Math.min(buf.length, left));
            if (read == -1) {
                break;
            }
            out.write(buf, 0, read);
            left -= read;
        }
    }

    private static void writeSimple(OutputStream out, String status)
            throws IOException {
        String body = status + "\n";
        out.write(("HTTP/1.1 " + status + "\r\nContent-Length: "
                + body.length() + "\r\nConnection: close\r\n\r\n"
                + body).getBytes(StandardCharsets.ISO_8859_1));
        out.flush();
    }

    private static void shutdownOutputQuietly(Socket s) {
        try {
            s.shutdownOutput();
        } catch (IOException ignored) {
        }
    }

    private static void closeQuietly(Socket s) {
        if (s != null) {
            try {
                s.close();
            } catch (IOException ignored) {
            }
        }
    }

    private static void closeQuietly(ServerSocket s) {
        if (s != null) {
            try {
                s.close();
            } catch (IOException ignored) {
            }
        }
    }
}

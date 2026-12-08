package com.riaddeveloper.aixfy;

import android.content.Context;
import android.util.Log;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.nio.charset.StandardCharsets;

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
 * response ends when the server closes). Started once from
 * {@link MainActivity#onCreate} on a background thread; the URL is
 * published through {@link TermuxSetup#publishProxyUrl} so
 * {@link TermuxSetup#env} can export it. Best effort: if the socket
 * cannot bind, this logs and returns null and the CLI falls back to
 * direct DNS (which fails on Android -- there is no resolv.conf
 * fallback any more; first-run.sh, which wrote one, is deleted).
 */
public final class LoopbackProxy {

    private static final String TAG = "LoopbackProxy";

    private static volatile ServerSocket server;
    private static volatile String proxyUrl;

    private LoopbackProxy() {
    }

    /**
     * Starts the proxy once (later calls return the same URL) and
     * publishes it. Returns the proxy URL, or null when it could
     * not be started.
     */
    public static synchronized String startAndPublish(Context ctx) {
        if (proxyUrl != null) {
            return proxyUrl;
        }
        try {
            server = new ServerSocket(0, 50, InetAddress.getByName("127.0.0.1"));
            int port = server.getLocalPort();
            proxyUrl = "http://127.0.0.1:" + port;
            Thread accept = new Thread(LoopbackProxy::acceptLoop, "aixfy-proxy");
            accept.setDaemon(true);
            accept.start();
            TermuxSetup.publishProxyUrl(ctx, proxyUrl);
            Log.i(TAG, "loopback proxy on " + proxyUrl);
        } catch (IOException e) {
            Log.w(TAG, "could not start loopback proxy", e);
            proxyUrl = null;
        }
        return proxyUrl;
    }

    private static void acceptLoop() {
        while (true) {
            Socket client;
            try {
                client = server.accept();
            } catch (IOException e) {
                // Server closed (or died): nothing more to accept.
                return;
            }
            Thread t = new Thread(() -> handle(client), "aixfy-proxy-conn");
            t.setDaemon(true);
            t.start();
        }
    }

    private static void handle(Socket client) {
        try {
            handleRequest(client);
        } catch (IOException ignored) {
            // Client went away mid-request; nothing to report.
        } finally {
            try {
                client.close();
            } catch (IOException ignored) {
            }
        }
    }

    private static void handleRequest(Socket client) throws IOException {
        InputStream in = client.getInputStream();
        OutputStream out = client.getOutputStream();
        BufferedReader reader = new BufferedReader(
                new InputStreamReader(in, StandardCharsets.ISO_8859_1));
        String requestLine = reader.readLine();
        if (requestLine == null || requestLine.isEmpty()) {
            return;
        }
        String[] parts = requestLine.split(" ", 3);
        if (parts.length < 2) {
            return;
        }
        String method = parts[0];
        String target = parts[1];

        // Headers, kept verbatim except the hop-by-hop ones.
        StringBuilder headers = new StringBuilder();
        String line;
        int contentLength = 0;
        while ((line = reader.readLine()) != null && !line.isEmpty()) {
            String lower = line.toLowerCase();
            if (lower.startsWith("proxy-connection:")
                    || lower.startsWith("proxy-authorization:")) {
                continue;
            }
            if (lower.startsWith("content-length:")) {
                try {
                    contentLength = Integer.parseInt(line.substring(15).trim());
                } catch (NumberFormatException ignored) {
                }
            }
            if (lower.startsWith("connection:")) {
                continue;
            }
            headers.append(line).append("\r\n");
        }

        if ("CONNECT".equalsIgnoreCase(method)) {
            handleConnect(client, target, in, out);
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
        Socket upstream = openUpstream(authority);
        try {
            OutputStream up = upstream.getOutputStream();
            up.write((method + " " + path + " HTTP/1.1\r\n").getBytes(StandardCharsets.ISO_8859_1));
            up.write(("Host: " + authority + "\r\n").getBytes(StandardCharsets.ISO_8859_1));
            up.write(headers.toString().getBytes(StandardCharsets.ISO_8859_1));
            up.write("Connection: close\r\n\r\n".getBytes(StandardCharsets.ISO_8859_1));
            // Request body, if any (Content-Length only; Maven and
            // Gradle do not send chunked request bodies through here).
            if (contentLength > 0) {
                copyN(reader, up, contentLength);
            }
            up.flush();
            // Response until the server closes (Connection: close).
            copyAll(upstream.getInputStream(), out);
            out.flush();
        } finally {
            upstream.close();
        }
    }

    private static void handleConnect(Socket client, String target, InputStream in,
            OutputStream out) throws IOException {
        Socket upstream = openUpstream(target);
        try {
            out.write("HTTP/1.1 200 Connection Established\r\n\r\n"
                    .getBytes(StandardCharsets.ISO_8859_1));
            out.flush();
            // Each direction shuts down its far side when it ends,
            // so neither pump can block forever on a half-open
            // connection (client EOF -> server sees EOF and answers
            // -> answer ends -> client sees EOF).
            Thread up = pumpThread(in, upstream.getOutputStream(),
                    () -> shutdownOutputQuietly(upstream));
            Thread down = pumpThread(upstream.getInputStream(), out,
                    () -> shutdownOutputQuietly(client));
            up.join();
            down.join();
        } catch (InterruptedException e) {
            Thread.currentThread().interrupt();
        } finally {
            upstream.close();
        }
    }

    private static void shutdownOutputQuietly(Socket s) {
        try {
            s.shutdownOutput();
        } catch (IOException ignored) {
        }
    }

    /** host or host:port (default 80 for http, 443 for CONNECT). */
    private static Socket openUpstream(String authority) throws IOException {
        String host = authority;
        int port = 80;
        int colon = authority.lastIndexOf(':');
        if (colon >= 0) {
            host = authority.substring(0, colon);
            try {
                port = Integer.parseInt(authority.substring(colon + 1));
            } catch (NumberFormatException e) {
                throw new IOException("bad proxy target: " + authority);
            }
        }
        // Plain java.net resolves through Android's system DNS --
        // exactly what the pure-Go binary cannot do on its own.
        return new Socket(host, port);
    }

    private static Thread pumpThread(InputStream in, OutputStream out,
            Runnable onDone) {
        Thread t = new Thread(() -> {
            try {
                copyAll(in, out);
            } catch (IOException ignored) {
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

    private static void copyAll(InputStream in, OutputStream out) throws IOException {
        byte[] buf = new byte[32 * 1024];
        int n;
        while ((n = in.read(buf)) != -1) {
            out.write(buf, 0, n);
        }
    }

    /** Copies exactly n bytes read as chars (request body, Latin-1). */
    private static void copyN(BufferedReader reader, OutputStream out, int n)
            throws IOException {
        char[] buf = new char[8192];
        int left = n;
        while (left > 0) {
            int read = reader.read(buf, 0, Math.min(buf.length, left));
            if (read == -1) {
                break;
            }
            // Body bytes round-trip through Latin-1 unchanged.
            out.write(new String(buf, 0, read).getBytes(StandardCharsets.ISO_8859_1));
            left -= read;
        }
    }

    private static void writeSimple(OutputStream out, String status) throws IOException {
        String body = status + "\n";
        out.write(("HTTP/1.1 " + status + "\r\nContent-Length: "
                + body.length() + "\r\nConnection: close\r\n\r\n"
                + body).getBytes(StandardCharsets.ISO_8859_1));
        out.flush();
    }
}

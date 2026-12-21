// Run ./prepare.sh first. Java 21 source launcher:
// LD_LIBRARY_PATH="$PWD/target/native${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}" \
//   java -cp 'target/dependency/*' Client.java ...
// push <ws-url> <cookie> <docs.json> [--db <directory>] [--continuous-until-idle]
// pull <ws-url> <cookie> <out.json>  [--db <directory>] [--continuous-until-idle]
// docs.json: [{"id":"note","body":{"user":"uidA","dbId":"uidA-NOTE_TREE"},
//              "attachments":{"page":{"content_type":"text/plain","data":"aGk="}}}]
// Body _attachments accepts the same base64 data/content_type shape. delete:true
// deletes an existing local document. Reuse --db for checkpoints and offline edits.
// Cookie may be a raw value, SyncGatewaySession=<value>, or @<file>.
// CBL 3.2 has no public subprotocol accessor. --capture-subprotocol forwards
// plaintext ws:// through a loopback proxy and prints only that request header.

import com.couchbase.lite.*;
import com.google.gson.Gson;
import com.google.gson.GsonBuilder;
import com.google.gson.reflect.TypeToken;
import java.io.*;
import java.net.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.*;
import java.util.*;
import java.util.concurrent.*;
import java.util.concurrent.atomic.AtomicReference;

public class Client {
    private static final Gson JSON = new GsonBuilder().setPrettyPrinting().create();

    public static void main(String[] args) {
        int exitCode = 1;
        try {
            execute(args);
            exitCode = 0;
        } catch (Exception failure) {
            failure.printStackTrace();
        }
        // All database/socket handles have closed. CBL's private OkHttp
        // dispatcher otherwise keeps this one-shot CLI alive for 60 seconds.
        System.exit(exitCode);
    }

    private static void execute(String[] args) throws Exception {
        if (args.length < 4 || !(args[0].equals("push") || args[0].equals("pull"))) {
            throw new IllegalArgumentException("push|pull <ws-url> <cookie|@file> <json-file> [--db <directory>] [--continuous-until-idle] [--capture-subprotocol]");
        }
        boolean push = args[0].equals("push"), continuous = false, capture = false;
        Path directory = null;
        for (int i = 4; i < args.length; i++) {
            switch (args[i]) {
                case "--db" -> directory = Path.of(args[++i]);
                case "--continuous-until-idle" -> continuous = true;
                case "--capture-subprotocol" -> capture = true;
                default -> throw new IllegalArgumentException("unknown option: " + args[i]);
            }
        }
        boolean temporary = directory == null;
        if (temporary) directory = Files.createTempDirectory("floox-cbl-");
        Files.createDirectories(directory);
        String cookie = args[2].startsWith("@") ? Files.readString(Path.of(args[2].substring(1))).trim() : args[2];
        if (cookie.startsWith("SyncGatewaySession=")) cookie = cookie.substring("SyncGatewaySession=".length());
        URI endpoint = URI.create(args[1]);
        CouchbaseLite.init(false, directory.toFile(), directory.resolve("scratch").toFile());
        Database.log.getConsole().setLevel(LogLevel.ERROR);
        try (CaptureProxy proxy = capture ? new CaptureProxy(endpoint) : null;
             Database database = new Database("client", new DatabaseConfiguration().setDirectory(directory.toString()))) {
            com.couchbase.lite.Collection collection = database.getDefaultCollection();
            if (push) ingest(collection, Path.of(args[3]));
            replicate(collection, proxy == null ? endpoint : proxy.endpoint(), cookie, push, continuous);
            if (proxy != null && !proxy.captured.await(5, TimeUnit.SECONDS)) throw new IOException("no WebSocket subprotocol captured");
            if (!push) export(collection, Path.of(args[3]));
        } finally {
            if (temporary) {
                try (var files = Files.walk(directory)) {
                    for (Path file : files.sorted(Comparator.reverseOrder()).toList()) Files.delete(file);
                }
            }
        }
    }

    @SuppressWarnings("unchecked")
    private static void ingest(com.couchbase.lite.Collection collection, Path file) throws Exception {
        List<Map<String,Object>> docs;
        try (Reader reader = Files.newBufferedReader(file)) {
            docs = JSON.fromJson(reader, new TypeToken<List<Map<String,Object>>>() {}.getType());
        }
        for (Map<String,Object> input : docs) {
            String id = (String) input.get("id");
            if (id == null || id.isEmpty()) throw new IllegalArgumentException("document id required");
            Document old = collection.getDocument(id);
            if (Boolean.TRUE.equals(input.get("delete"))) {
                if (old == null) throw new IllegalArgumentException("cannot delete missing document: " + id);
                collection.delete(old);
                continue;
            }
            Map<String,Object> body = new LinkedHashMap<>((Map<String,Object>) input.get("body"));
            Object embedded = body.remove("_attachments");
            Map<String,Object> attachments = new LinkedHashMap<>();
            if (embedded != null) attachments.putAll((Map<String,Object>) embedded);
            if (input.get("attachments") != null) attachments.putAll((Map<String,Object>) input.get("attachments"));
            MutableDocument doc = old == null ? new MutableDocument(id) : old.toMutable();
            doc.setData(body);
            for (var entry : attachments.entrySet()) {
                Map<String,Object> attachment = (Map<String,Object>) entry.getValue();
                String contentType = (String) attachment.getOrDefault("content_type", "application/octet-stream");
                byte[] bytes = Base64.getDecoder().decode((String) attachment.get("data"));
                doc.setBlob(entry.getKey(), new Blob(contentType, bytes));
            }
            collection.save(doc);
        }
    }

    private static void replicate(com.couchbase.lite.Collection collection, URI endpoint, String cookie, boolean push, boolean continuous) throws Exception {
        ReplicatorConfiguration config = new ReplicatorConfiguration(new URLEndpoint(endpoint))
            .addCollection(collection, new CollectionConfiguration())
            .setType(push ? ReplicatorType.PUSH : ReplicatorType.PULL)
            .setAuthenticator(new SessionAuthenticator(cookie))
            .setMaxAttempts(1).setContinuous(continuous);
        CountDownLatch stopped = new CountDownLatch(1);
        AtomicReference<Exception> failure = new AtomicReference<>();
        try (Replicator replicator = new Replicator(config)) {
            // CBL's default listener executor owns a non-daemon thread that
            // outlives closed databases. Direct callbacks need no global pool.
            replicator.addDocumentReplicationListener(Runnable::run, event -> {
                for (ReplicatedDocument doc : event.getDocuments()) {
                    if (doc.getError() != null) failure.compareAndSet(null, new IOException("document " + doc.getID() + ": " + doc.getError(), doc.getError()));
                }
            });
            replicator.addChangeListener(Runnable::run, event -> {
                ReplicatorStatus status = event.getStatus();
                if (status.getError() != null) failure.compareAndSet(null, status.getError());
                if (continuous && status.getActivityLevel() == ReplicatorActivityLevel.IDLE) replicator.stop();
                if (status.getActivityLevel() == ReplicatorActivityLevel.STOPPED) stopped.countDown();
            });
            replicator.start();
            if (!stopped.await(60, TimeUnit.SECONDS)) {
                replicator.stop();
                stopped.await(10, TimeUnit.SECONDS);
                throw new IOException("replication timed out");
            }
            if (failure.get() != null) throw failure.get();
        }
    }

    private static void export(com.couchbase.lite.Collection collection, Path file) throws Exception {
        List<Map<String,Object>> output = new ArrayList<>();
        Query query = QueryBuilder.select(SelectResult.expression(Meta.id).as("id"))
            .from(DataSource.collection(collection)).orderBy(Ordering.expression(Meta.id));
        try (ResultSet results = query.execute()) {
            for (Result row : results) {
                Document doc = collection.getDocument(row.getString("id"));
                Map<String,Object> body = new LinkedHashMap<>(doc.toMap());
                Map<String,Object> attachments = new TreeMap<>();
                for (var iterator = body.entrySet().iterator(); iterator.hasNext();) {
                    var entry = iterator.next();
                    if (entry.getValue() instanceof Blob blob) {
                        attachments.put(entry.getKey(), Map.of("content_type", blob.getContentType(), "data", Base64.getEncoder().encodeToString(blob.getContent())));
                        iterator.remove();
                    }
                }
                output.add(Map.of("id",doc.getId(),"body",body,"attachments",attachments));
            }
        }
        try (Writer writer = Files.newBufferedWriter(file)) { JSON.toJson(output, writer); }
    }

    // Raw forwarding keeps the SDK's real handshake intact. Never log the
    // Cookie header or mutate the bytes under test. TLS capture is not supported.
    private static final class CaptureProxy implements AutoCloseable {
        final ServerSocket listener;
        final URI target;
        final CountDownLatch captured = new CountDownLatch(1);
        volatile Socket client, upstream;
        CaptureProxy(URI target) throws IOException {
            if (!"ws".equals(target.getScheme())) throw new IllegalArgumentException("subprotocol capture requires plaintext ws:// test endpoint");
            this.target = target;
            listener = new ServerSocket(0, 1, InetAddress.getLoopbackAddress());
            Thread.ofVirtual().start(() -> {
                try {
                    client = listener.accept();
                    upstream = new Socket(target.getHost(), target.getPort() < 0 ? 80 : target.getPort());
                    client.setSoTimeout(15000);
                    ByteArrayOutputStream header = new ByteArrayOutputStream();
                    InputStream input = client.getInputStream();
                    int state = 0;
                    while (header.size() < 65536 && state != 4) {
                        int b = input.read();
                        if (b < 0) throw new EOFException();
                        header.write(b);
                        state = b == "\r\n\r\n".charAt(state) ? state + 1 : (b == '\r' ? 1 : 0);
                    }
                    if (state != 4) throw new IOException("oversized WebSocket upgrade");
                    for (String line : header.toString(StandardCharsets.ISO_8859_1).split("\r\n")) {
                        if (line.toLowerCase(Locale.ROOT).startsWith("sec-websocket-protocol:")) {
                            System.out.println(line);
                            captured.countDown();
                        }
                    }
                    upstream.getOutputStream().write(header.toByteArray());
                    client.setSoTimeout(0);
                    Thread.ofVirtual().start(() -> pipe(upstream, client));
                    pipe(client, upstream);
                } catch (IOException e) {
                    // Replication reports connection failure; closing this proxy
                    // normally also interrupts its blocking reads.
                }
            });
        }
        URI endpoint() throws URISyntaxException {
            return new URI("ws",null,"127.0.0.1",listener.getLocalPort(),target.getPath(),target.getQuery(),null);
        }
        static void pipe(Socket source, Socket destination) {
            try { source.getInputStream().transferTo(destination.getOutputStream()); }
            catch (IOException e) { /* Socket close ends forwarding. */ }
        }
        public void close() throws IOException {
            listener.close();
            if (client != null) client.close();
            if (upstream != null) upstream.close();
        }
    }
}

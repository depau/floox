package replicator

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	blip "github.com/couchbase/go-blip"
	"golang.org/x/net/websocket"
)

// conn is one authenticated tablet replication connection.
type conn struct {
	r           *Replicator
	ctx         context.Context
	userID, uid string
}

// Serve upgrades an authenticated request to a BLIP replication connection
// for userID and serves it until the peer disconnects or the request
// context ends (the device session was revoked).
func (r *Replicator) Serve(w http.ResponseWriter, req *http.Request, userID string) {
	var uid string
	if err := r.db.QueryRowContext(req.Context(), `SELECT COALESCE(boox_uid, '') FROM users WHERE id = ?`, userID).Scan(&uid); err != nil || uid == "" {
		http.Error(w, "unknown user", http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	c := &conn{r: r, ctx: ctx, userID: userID, uid: uid}
	bctx, err := blip.NewContext("CBMobile_3", "CBMobile_2")
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	bctx.Logger = func(_ blip.LogEventType, format string, args ...any) {
		r.Logger.Debug("blip: " + fmt.Sprintf(format, args...))
	}
	bctx.HandlerForProfile = map[string]blip.Handler{
		"getCheckpoint":   c.getCheckpoint,
		"setCheckpoint":   c.setCheckpoint,
		"getCollections":  c.getCollections,
		"subChanges":      c.subChanges,
		"changes":         c.changes,
		"proposeChanges":  c.proposeChanges,
		"rev":             c.rev,
		"norev":           func(*blip.Message) {},
		"getAttachment":   c.getAttachment,
		"proveAttachment": c.proveAttachment,
		"getRev":          c.getRev,
	}
	serve := bctx.WebSocketHandler()
	server := websocket.Server{Handshake: bctx.WebSocketHandshake(), Handler: func(ws *websocket.Conn) {
		go func() { <-ctx.Done(); ws.Close() }()
		r.Logger.Debug("replicator connected", "user", userID, "protocol", bctx.ActiveSubprotocol())
		serve(ws)
	}}
	server.ServeHTTP(w, req)
}

func fail(rq *blip.Message, status int, message string) {
	rq.Response().SetError("HTTP", status, message)
}

func (c *conn) getCheckpoint(rq *blip.Message) {
	rev, body, err := c.r.checkpoint(c.ctx, c.userID, rq.Properties["client"])
	switch {
	case err != nil:
		fail(rq, 500, err.Error())
	case rev == "":
		fail(rq, 404, "missing")
	default:
		resp := rq.Response()
		resp.Properties["rev"] = rev
		resp.SetBody(body)
	}
}

func (c *conn) setCheckpoint(rq *blip.Message) {
	body, err := rq.Body()
	if err != nil || !json.Valid(body) {
		fail(rq, 400, "invalid checkpoint")
		return
	}
	rev, err := c.r.setCheckpoint(c.ctx, c.userID, rq.Properties["client"], rq.Properties["rev"], body)
	if errors.Is(err, ErrConflict) {
		fail(rq, 409, "checkpoint revision mismatch")
		return
	}
	if err != nil {
		fail(rq, 500, err.Error())
		return
	}
	rq.Response().Properties["rev"] = rev
}

// getCollections answers for the default collection only.
func (c *conn) getCollections(rq *blip.Message) {
	var in struct {
		Collections   []string `json:"collections"`
		CheckpointIDs []string `json:"checkpoint_ids"`
	}
	if err := rq.ReadJSONBody(&in); err != nil || len(in.Collections) != len(in.CheckpointIDs) {
		fail(rq, 400, "invalid getCollections")
		return
	}
	out := make([]any, len(in.Collections))
	for i, name := range in.Collections {
		if name != "_default" && name != "_default._default" {
			continue
		}
		rev, body, err := c.r.checkpoint(c.ctx, c.userID, in.CheckpointIDs[i])
		if err != nil {
			fail(rq, 500, err.Error())
			return
		}
		checkpoint := map[string]any{}
		if rev != "" {
			if err := json.Unmarshal(body, &checkpoint); err != nil {
				fail(rq, 500, err.Error())
				return
			}
			checkpoint["_rev"] = rev
		}
		out[i] = checkpoint
	}
	_ = rq.Response().SetJSONBody(out)
}

// subChanges starts sending this user's changes; the response is sent at
// once and the changes follow as separate requests.
func (c *conn) subChanges(rq *blip.Message) {
	p := rq.Properties
	since, _ := strconv.ParseInt(strings.Trim(p["since"], `"`), 10, 64)
	batch, _ := strconv.Atoi(p["batch"])
	if batch <= 0 || batch > 500 {
		batch = 200
	}
	var channels map[string]bool
	if p["filter"] == "sync_gateway/bychannel" {
		channels = map[string]bool{}
		for _, ch := range strings.Split(p["channels"], ",") {
			channels[strings.TrimSpace(ch)] = true
		}
	}
	var docIDs map[string]bool
	if body, _ := rq.Body(); len(body) > 0 {
		var in struct {
			DocIDs []string `json:"docIDs"`
		}
		if json.Unmarshal(body, &in) == nil && in.DocIDs != nil {
			docIDs = map[string]bool{}
			for _, id := range in.DocIDs {
				docIDs[id] = true
			}
		}
	}
	keep := func(ch change) bool {
		if p["activeOnly"] == "true" && ch.Deleted {
			return false
		}
		if docIDs != nil && !docIDs[ch.DocID] {
			return false
		}
		return channels == nil || channels[c.uid] || channels[ch.DbID]
	}
	c.r.Logger.Debug("replicator subChanges", "user", c.userID, "since", since, "continuous", p["continuous"] == "true")
	go c.pull(rq.Sender, since, batch, p["continuous"] == "true", keep)
}

func (c *conn) pull(sender *blip.Sender, since int64, batch int, continuous bool, keep func(change) bool) {
	var wake chan struct{}
	if continuous {
		var cancel func()
		wake, cancel = c.r.subscribe(c.userID)
		defer cancel()
	}
	caughtUp := false
	for {
		rows, err := c.r.changes(c.ctx, c.userID, since, batch)
		if err != nil {
			c.r.Logger.Error("replicator changes", "error", err)
			return
		}
		var send []change
		for _, ch := range rows {
			since = ch.Seq
			if keep(ch) {
				send = append(send, ch)
			}
		}
		if len(send) > 0 && !c.sendChanges(sender, send) {
			return
		}
		if len(rows) > 0 {
			continue
		}
		if !caughtUp {
			caughtUp = true
			msg := blip.NewRequest()
			msg.SetProfile("changes")
			_ = msg.SetJSONBody([]any{})
			if !sender.Send(msg) {
				return
			}
		}
		if !continuous {
			return
		}
		select {
		case <-wake:
		case <-c.ctx.Done():
			return
		}
	}
}

// sendChanges offers one batch and sends every revision the peer asks for,
// waiting for their responses before the next batch.
func (c *conn) sendChanges(sender *blip.Sender, list []change) bool {
	entries := make([][]any, len(list))
	for i, ch := range list {
		entries[i] = []any{ch.Seq, ch.DocID, ch.RevID}
		if ch.Deleted {
			entries[i] = append(entries[i], 1)
		}
	}
	msg := blip.NewRequest()
	msg.SetProfile("changes")
	_ = msg.SetJSONBody(entries)
	if !sender.Send(msg) {
		return false
	}
	resp := msg.Response()
	if resp.Type() == blip.ErrorType {
		return false
	}
	var wants []json.RawMessage
	if body, _ := resp.Body(); len(body) > 0 && json.Unmarshal(body, &wants) != nil {
		return false
	}
	limit := maxHistory
	if n, err := strconv.Atoi(resp.Properties["maxHistory"]); err == nil && n > 0 && n < limit {
		limit = n
	}
	var pending []*blip.Message
	for i, want := range wants {
		var have []string
		if i >= len(list) || json.Unmarshal(want, &have) != nil || bytes.Equal(want, []byte("null")) {
			continue
		}
		ch := list[i]
		known := map[string]bool{}
		for _, rev := range have {
			known[rev] = true
		}
		history, err := c.r.history(c.ctx, c.userID, ch.DocID, ch.RevID, limit, known)
		if err != nil {
			c.r.Logger.Error("replicator history", "error", err)
			return false
		}
		rev := blip.NewRequest()
		rev.SetProfile("rev")
		rev.Properties["id"] = ch.DocID
		rev.Properties["rev"] = ch.RevID
		rev.Properties["sequence"] = strconv.FormatInt(ch.Seq, 10)
		if len(history) > 0 {
			rev.Properties["history"] = strings.Join(history, ",")
		}
		body := ch.Body
		if len(body) == 0 {
			body = []byte("{}")
		}
		if ch.Deleted {
			rev.Properties["deleted"] = "1"
		}
		rev.SetBody(body)
		if !sender.Send(rev) {
			return false
		}
		pending = append(pending, rev)
	}
	for _, rev := range pending {
		if resp := rev.Response(); resp.Type() == blip.ErrorType {
			body, _ := resp.Body()
			c.r.Logger.Warn("replicator: peer refused revision", "doc", rev.Properties["id"], "error", resp.Properties["Error-Code"], "message", string(body))
		}
	}
	return true
}

// changes is refused like Sync Gateway in conflict-free mode, so the peer
// switches to proposeChanges.
func (c *conn) changes(rq *blip.Message) { fail(rq, 409, "use proposeChanges") }

func (c *conn) proposeChanges(rq *blip.Message) {
	var items [][]any
	if err := rq.ReadJSONBody(&items); err != nil {
		fail(rq, 400, "invalid proposeChanges")
		return
	}
	out := make([]any, len(items))
	last := -1
	for i, item := range items {
		var docID, revID, serverRev string
		if len(item) >= 2 {
			docID, _ = item[0].(string)
			revID, _ = item[1].(string)
		}
		if len(item) >= 3 {
			serverRev, _ = item[2].(string)
		}
		cur, exists, err := c.r.current(c.ctx, c.r.db, c.userID, docID)
		if err != nil {
			fail(rq, 500, err.Error())
			return
		}
		known, err := c.r.known(c.ctx, c.userID, docID, revID)
		if err != nil {
			fail(rq, 500, err.Error())
			return
		}
		switch {
		case known:
			out[i], last = 304, i
		case !exists || cur.RevID == serverRev || cur.Deleted && serverRev == "":
			out[i] = 0
		case rq.Properties["conflictIncludesRev"] == "true":
			out[i], last = map[string]any{"status": 409, "rev": cur.RevID}, i
		default:
			out[i], last = 409, i
		}
	}
	// LiteCore sends an empty change list as noreply to say it's caught up.
	resp := rq.Response()
	if resp == nil {
		return
	}
	resp.Properties["maxHistory"] = strconv.Itoa(maxHistory)
	_ = resp.SetJSONBody(out[:last+1])
}

// rev stores a pushed revision after fetching the attachments it references.
func (c *conn) rev(rq *blip.Message) {
	raw, err := rq.Body()
	if err != nil {
		fail(rq, 400, "invalid body")
		return
	}
	doc := map[string]json.RawMessage{}
	if len(raw) > 0 && json.Unmarshal(raw, &doc) != nil {
		fail(rq, 400, "invalid body")
		return
	}
	p := rq.Properties
	docID, revID := p["id"], p["rev"]
	if docID == "" {
		_ = json.Unmarshal(doc["_id"], &docID)
	}
	if revID == "" {
		_ = json.Unmarshal(doc["_rev"], &revID)
	}
	deleted := p["deleted"] == "1" || p["deleted"] == "true" || string(doc["_deleted"]) == "true"
	var history []string
	for _, h := range strings.Split(p["history"], ",") {
		if h = strings.TrimSpace(h); h != "" {
			history = append(history, h)
		}
	}
	if docID == "" || generation(revID) == 0 {
		fail(rq, 400, "missing document or revision id")
		return
	}
	cur, exists, err := c.r.current(c.ctx, c.r.db, c.userID, docID)
	if err != nil {
		fail(rq, 500, err.Error())
		return
	}
	if !c.allowed(doc, cur, exists) {
		fail(rq, 403, "outside native library")
		return
	}
	for _, digest := range digests(doc) {
		if err := c.fetchAttachment(rq.Sender, docID, digest); err != nil {
			fail(rq, 502, "attachment "+digest+": "+err.Error())
			return
		}
	}
	stripMeta(doc)
	body, _ := json.Marshal(doc)
	stored, err := c.r.put(c.ctx, c.userID, docID, revID, history, deleted, body)
	if errors.Is(err, ErrConflict) {
		fail(rq, 409, "Document revision conflict")
		return
	}
	if err != nil {
		fail(rq, 500, err.Error())
		return
	}
	if stored {
		// The revision is durable, so the peer is not made to retry and must not
		// cancel its projection by disconnecting. Reproject repairs a failure.
		if err := c.r.ingest(context.WithoutCancel(c.ctx), c.userID, docID, revID, deleted, body); err != nil {
			c.r.Logger.Error("replicator ingest", "doc", docID, "error", err)
		}
	}
}

// allowed applies the Sync Gateway sync function's ownership rule: the
// document's owner is this user, never changes, and its scope is the
// owner's "<uid>-…" database.
func (c *conn) allowed(doc map[string]json.RawMessage, cur revision, exists bool) bool {
	var user, scope, oldUser, oldScope string
	_ = json.Unmarshal(doc["user"], &user)
	_ = json.Unmarshal(doc["dbId"], &scope)
	if exists {
		var old struct {
			User string `json:"user"`
			DbID string `json:"dbId"`
		}
		_ = json.Unmarshal(cur.Body, &old)
		oldUser, oldScope = old.User, old.DbID
	}
	if user == "" {
		user = oldUser
	}
	if scope == "" {
		scope = oldScope
	}
	return user == c.uid && (oldUser == "" || oldUser == user) && strings.HasPrefix(scope, user+"-")
}

// digests lists the attachment digests a revision references: CBL blobs
// anywhere in the body and legacy _attachments entries.
func digests(doc map[string]json.RawMessage) []string {
	seen := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if d, ok := v["digest"].(string); ok && (v["@type"] == "blob" || v["stub"] != nil || v["revpos"] != nil || v["length"] != nil) {
				seen[d] = true
			}
			for _, child := range v {
				walk(child)
			}
		case []any:
			for _, child := range v {
				walk(child)
			}
		}
	}
	for _, raw := range doc {
		var v any
		if json.Unmarshal(raw, &v) == nil {
			walk(v)
		}
	}
	out := make([]string, 0, len(seen))
	for d := range seen {
		out = append(out, d)
	}
	return out
}

// fetchAttachment asks the peer for an attachment this user does not hold
// yet and stores it after checking its digest.
func (c *conn) fetchAttachment(sender *blip.Sender, docID, digest string) error {
	if _, err := c.r.blobs.Stat(c.ctx, blobKey(c.userID, digest)); err == nil {
		return nil
	}
	msg := blip.NewRequest()
	msg.SetProfile("getAttachment")
	msg.Properties["digest"] = digest
	msg.Properties["docID"] = docID
	if !sender.Send(msg) {
		return errors.New("connection closed")
	}
	resp := msg.Response()
	data, err := resp.Body()
	if err != nil {
		return err
	}
	if resp.Type() == blip.ErrorType {
		return fmt.Errorf("peer error %s", resp.Properties["Error-Code"])
	}
	return c.r.storeAttachment(c.ctx, c.userID, digest, data)
}

// storeAttachment verifies a sha1 digest and stores the bytes.
func (r *Replicator) storeAttachment(ctx context.Context, userID, digest string, data []byte) error {
	if strings.HasPrefix(digest, "sha1-") {
		sum := sha1.Sum(data)
		if "sha1-"+base64.StdEncoding.EncodeToString(sum[:]) != digest {
			return errors.New("digest mismatch")
		}
	}
	_, err := r.blobs.Put(ctx, blobKey(userID, digest), bytes.NewReader(data))
	return err
}

func (c *conn) attachment(digest string) ([]byte, error) {
	f, err := c.r.blobs.Open(c.ctx, blobKey(c.userID, digest))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(f)
}

func (c *conn) getAttachment(rq *blip.Message) {
	data, err := c.attachment(rq.Properties["digest"])
	if err != nil {
		fail(rq, 404, "missing attachment")
		return
	}
	resp := rq.Response()
	resp.SetCompressed(rq.Properties["compress"] == "true")
	resp.SetBody(data)
}

// proveAttachment answers sha1(len(nonce) || nonce || data).
func (c *conn) proveAttachment(rq *blip.Message) {
	nonce, err := rq.Body()
	if err != nil || len(nonce) < 1 || len(nonce) > 255 {
		fail(rq, 400, "invalid nonce")
		return
	}
	data, err := c.attachment(rq.Properties["digest"])
	if err != nil {
		fail(rq, 404, "missing attachment")
		return
	}
	h := sha1.New()
	h.Write([]byte{byte(len(nonce))})
	h.Write(nonce)
	h.Write(data)
	rq.Response().SetBody([]byte("sha1-" + base64.StdEncoding.EncodeToString(h.Sum(nil))))
}

// getRev returns the current revision of a document.
func (c *conn) getRev(rq *blip.Message) {
	cur, exists, err := c.r.current(c.ctx, c.r.db, c.userID, rq.Properties["id"])
	if err != nil {
		fail(rq, 500, err.Error())
		return
	}
	if !exists || rq.Properties["rev"] != "" && rq.Properties["rev"] != cur.RevID {
		fail(rq, 404, "missing")
		return
	}
	resp := rq.Response()
	resp.Properties["rev"] = cur.RevID
	if cur.Deleted {
		resp.Properties["deleted"] = "1"
	}
	body := cur.Body
	if len(body) == 0 {
		body = []byte("{}")
	}
	resp.SetBody(body)
}

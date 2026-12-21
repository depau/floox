//go:build e2e && sg

package e2e

import (
	"bytes"
	"crypto/hmac"
	"crypto/md5"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestBooks uploads a book on the web, then checks that the tablet sees
// the cloud-book record over CBL and downloads its bytes over OSS.
func TestBooks(t *testing.T) {
	f := startSync(t)
	a, b := f.pair(t, "alice"), f.pair(t, "bob")
	raw := bytes.Repeat([]byte("synthetic epub bytes "), 200)
	sum := md5.Sum(append(append(append([]byte{}, raw[:512]...), raw[len(raw)/2-256:len(raw)/2+256]...), raw[len(raw)-512:]...))
	fingerprint := hex.EncodeToString(sum[:])

	page, err := a.Client.Get(f.Base + "/library")
	if err != nil {
		t.Fatal(err)
	}
	html, _ := io.ReadAll(page.Body)
	page.Body.Close()
	csrf := regexp.MustCompile(`name="csrf" value="([^"]+)"`).FindSubmatch(html)
	if page.StatusCode != 200 || len(csrf) != 2 {
		t.Fatalf("library page HTTP %d without a form token", page.StatusCode)
	}
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	form.WriteField("csrf", string(csrf[1]))
	part, _ := form.CreateFormFile("book", "Synthetic.epub")
	part.Write(raw)
	form.Close()
	response, err := a.Client.Post(f.Base+"/library", form.FormDataContentType(), &body)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	id := strings.TrimPrefix(response.Request.URL.Path, "/library/")
	if response.StatusCode != 200 || id == response.Request.URL.Path {
		t.Fatalf("upload ended HTTP %d at %s", response.StatusCode, response.Request.URL.Path)
	}

	found := false
	for _, doc := range f.pull(t, a) {
		encoded, _ := json.Marshal(doc)
		found = found || strings.Contains(string(encoded), fingerprint) && strings.Contains(string(encoded), id)
	}
	if !found {
		t.Fatal("Alice's tablet did not pull the published book record")
	}
	for _, doc := range f.pull(t, b) {
		if encoded, _ := json.Marshal(doc); strings.Contains(string(encoded), fingerprint) {
			t.Fatal("Bob's tablet pulled Alice's book")
		}
	}

	var sts struct {
		Data struct{ AccessKeyID, AccessKeySecret, SecurityToken string }
	}
	f.requestJSON(t, http.DefaultClient, "GET", "/api/1/config/stss", a.Token, nil, &sts)
	key := a.UID + "/reader/" + id + "/book/Synthetic.epub"
	request, err := http.NewRequestWithContext(f.ctx, "GET", f.Base+"/"+key, nil)
	if err != nil {
		t.Fatal(err)
	}
	date := time.Now().UTC().Format(http.TimeFormat)
	request.Header.Set("Date", date)
	request.Header.Set("X-Oss-Security-Token", sts.Data.SecurityToken)
	signature := hmac.New(sha1.New, []byte(sts.Data.AccessKeySecret))
	signature.Write([]byte("GET\n\n\n" + date + "\nx-oss-security-token:" + sts.Data.SecurityToken + "\n/ps-" + a.UID + "/" + key))
	request.Header.Set("Authorization", "OSS "+sts.Data.AccessKeyID+":"+base64.StdEncoding.EncodeToString(signature.Sum(nil)))
	response, err = http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(response.Body)
	response.Body.Close()
	if err != nil || response.StatusCode != 200 || !bytes.Equal(got, raw) {
		t.Fatalf("OSS GET HTTP %d, %d bytes: %v", response.StatusCode, len(got), err)
	}
}

package api

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

func batchBody(t *testing.T, operations ...string) (string, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for _, op := range operations {
		p, err := w.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {"application/http"},
			"Content-Transfer-Encoding": {"binary"},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(p, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": w.Boundary()}), b.String()
}

func batchRequest(h http.Handler, token, prefer, media, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "http://example.com"+apiPath+"$batch", strings.NewReader(body))
	r.Header.Set("Content-Type", media)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if prefer != "" {
		r.Header.Set("Prefer", prefer)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

type batchResult struct {
	status int
	header http.Header
	body   string
}

func batchResults(t *testing.T, w *httptest.ResponseRecorder) []batchResult {
	t.Helper()
	return readBatchResults(t, w.Code, w.Header(), w.Body)
}

func readBatchResults(t *testing.T, status int, header http.Header, body io.Reader) []batchResult {
	t.Helper()
	if status != 200 {
		content, _ := io.ReadAll(body)
		t.Fatalf("batch status %d: %s", status, content)
	}
	media, params, err := mime.ParseMediaType(header.Get("Content-Type"))
	if err != nil || media != "multipart/mixed" {
		t.Fatalf("unexpected media %s: %v", media, err)
	}
	reader := multipart.NewReader(body, params["boundary"])
	var results []batchResult
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if part.Header.Get("Content-Type") != "application/http" || part.Header.Get("Content-Transfer-Encoding") != "binary" {
			t.Fatal(part.Header)
		}
		response, err := http.ReadResponse(bufio.NewReader(part), &http.Request{Method: "GET"})
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(response.Body)
		response.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		results = append(results, batchResult{response.StatusCode, response.Header, string(body)})
	}
	return results
}

func batchGET(target string) string { return "GET " + target + " HTTP/1.1\r\n\r\n" }

func TestBatchReadsPreserveOrderAndIdentity(t *testing.T) {
	b := &testStore{}
	h := New(testVerifier{}, b, nil)
	media, body := batchBody(t,
		batchGET(apiPath+"WhoAmI"),
		batchGET("http://example.com"+apiPath+"accounts("+rowID+")?$select=name,secret"),
		batchGET("accounts("+otherID+")"),
		batchGET("accounts?$select=name"),
	)
	for _, token := range []string{"", "invalid", "unknown"} {
		w := batchRequest(h, token, "", media, body)
		if token == "unknown" && w.Code != 403 || token != "unknown" && w.Code != 401 {
			t.Fatalf("%s: %d", token, w.Code)
		}
	}
	if b.reads != 0 {
		t.Fatal("unauthorized request reached data")
	}
	w := batchRequest(h, "reader", "", media, body)
	res := batchResults(t, w)
	if len(res) != 3 || res[0].status != 200 || res[1].status != 200 || res[2].status != 404 {
		t.Fatalf("unexpected stop-on-error response: %+v", res)
	}
	if !strings.Contains(res[0].body, readerID) || strings.Contains(res[1].body, "protected-test-value") || b.lastPrincipal != readerID {
		t.Fatal("reader identity or field policy lost")
	}
	for _, r := range res {
		if r.header.Get("OData-Version") != "4.0" || r.header.Get("Cache-Control") != "no-store" {
			t.Fatal(r.header)
		}
	}
	w = batchRequest(h, "admin", "odata.continue-on-error", media, body)
	res = batchResults(t, w)
	if len(res) != 4 || res[2].status != 404 || res[3].status != 200 || !strings.Contains(res[1].body, "protected-test-value") || w.Header().Get("Preference-Applied") != "odata.continue-on-error" {
		t.Fatalf("unexpected continue response: %+v", res)
	}
	if b.writes != 0 {
		t.Fatal("read-only batch performed write")
	}
}

func TestBatchPreflightsEveryPart(t *testing.T) {
	for _, tc := range []struct {
		name, op string
		want     int
	}{
		{"mutation", "DELETE " + apiPath + "accounts(" + rowID + ") HTTP/1.1\r\n\r\n", 501},
		{"auth override", "GET accounts HTTP/1.1\r\nAuthorization: Bearer admin\r\n\r\n", 400},
		{"impersonation", "GET accounts HTTP/1.1\r\nMSCRMCallerID: " + adminID + "\r\n\r\n", 400},
		{"forwarding", "GET accounts HTTP/1.1\r\nX-Forwarded-Host: evil.test\r\n\r\n", 400},
		{"absolute external", batchGET("http://evil.test" + apiPath + "accounts"), 400},
		{"scheme mismatch", batchGET("https://example.com" + apiPath + "accounts"), 400},
		{"foreign scheme", batchGET("ftp://example.com" + apiPath + "accounts"), 400},
		{"absolute host override", "GET http://example.com" + apiPath + "accounts HTTP/1.1\r\nHost: evil.test\r\n\r\n", 400},
		{"host override", "GET accounts HTTP/1.1\r\nHost: evil.test\r\n\r\n", 400},
		{"userinfo", batchGET("http://admin@example.com" + apiPath + "accounts"), 400},
		{"scheme relative", batchGET("//evil.test" + apiPath + "accounts"), 400},
		{"nested", batchGET("$batch"), 400},
		{"encoded nested", batchGET("%24batch"), 400},
		{"outside service", batchGET("/health"), 400},
		{"traversal", batchGET(apiPath + "%2e%2e/accounts"), 400},
		{"fragment", batchGET("accounts#b"), 400},
		{"GET body", "GET accounts HTTP/1.1\r\nContent-Length: 1\r\n\r\nx", 400},
		{"chunked", "GET accounts HTTP/1.1\r\nTransfer-Encoding: chunked\r\n\r\n0\r\n\r\n", 400},
		{"smuggled", batchGET("accounts") + batchGET("WhoAmI"), 400},
		{"length", batchGET("accounts?x=" + strings.Repeat("x", batchURLLimit)), 413},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &testStore{}
			h := New(testVerifier{}, b, nil)
			media, body := batchBody(t, batchGET("accounts"), tc.op)
			w := batchRequest(h, "reader", "odata.continue-on-error", media, body)
			if w.Code != tc.want || b.reads != 0 || b.writes != 0 {
				t.Fatalf("status=%d reads=%d writes=%d body=%s", w.Code, b.reads, b.writes, w.Body.String())
			}
		})
	}
}

func TestBatchEnvelopeLimitsAndChangeset(t *testing.T) {
	b := &testStore{}
	h := New(testVerifier{}, b, nil)
	media, body := batchBody(t, batchGET("accounts"))
	for _, tc := range []struct {
		name, media, body string
		want              int
	}{
		{"missing boundary", "multipart/mixed", body, 400},
		{"truncated", media, body[:len(body)-8], 400},
		{"oversized", media, strings.Repeat("x", batchRequestLimit+1), 413},
		{"changeset", "multipart/mixed;boundary=outer", "--outer\r\nContent-Type: multipart/mixed;boundary=changes\r\n\r\n--changes--\r\n--outer--\r\n", 501},
		{"base64", "multipart/mixed;boundary=outer", "--outer\r\nContent-Type: application/http\r\nContent-Transfer-Encoding: base64\r\n\r\nabc\r\n--outer--\r\n", 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := batchRequest(h, "admin", "", tc.media, tc.body)
			if w.Code != tc.want || b.reads != 0 || b.writes != 0 {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
		})
	}
	ops := make([]string, batchOperationLimit+1)
	for i := range ops {
		ops[i] = batchGET("accounts")
	}
	m, body := batchBody(t, ops...)
	if w := batchRequest(h, "admin", "", m, body); w.Code != 413 || b.reads != 0 {
		t.Fatalf("%d %s", w.Code, w.Body.String())
	}
	if w := batchRequest(h, "admin", "return=representation", media, body); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if w := request(t, h, "GET", "$batch", "admin", ""); w.Code != 405 {
		t.Fatal(w.Code)
	}
}

func TestBoundedBatchResponse(t *testing.T) {
	w := &batchResponseWriter{header: make(http.Header), body: boundedBatchBuffer{limit: 12}}
	if _, err := io.WriteString(w, strings.Repeat("x", 13)); err == nil || !w.body.exceeded || w.body.buf.Len() != 0 {
		t.Fatal("response limit bypassed")
	}
	buf := &boundedBatchBuffer{limit: 10}
	if _, err := fmt.Fprint(buf, strings.Repeat("y", 11)); err == nil || !buf.exceeded || buf.buf.Len() != 0 {
		t.Fatal("envelope limit bypassed")
	}
}

type largeBatchStore struct {
	testStore
	name string
}

func (s *largeBatchStore) Accounts(context.Context, security.Principal) ([]records.Account, error) {
	s.reads++
	return []records.Account{{ID: rowID, Name: s.name}}, nil
}

func TestBatchResponseLimitsAtHTTPBoundary(t *testing.T) {
	for _, tc := range []struct {
		name        string
		size, count int
	}{
		{"single part", batchPartResponseLimit, 1},
		{"aggregate", batchPartResponseLimit - 1024, 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &largeBatchStore{name: strings.Repeat("x", tc.size)}
			h := New(testVerifier{}, b, nil)
			ops := make([]string, tc.count)
			for i := range ops {
				ops[i] = batchGET("accounts")
			}
			media, body := batchBody(t, ops...)
			w := batchRequest(h, "admin", "", media, body)
			if w.Code != 413 || !strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") ||
				w.Body.Len() > 1024 || b.writes != 0 {
				t.Fatalf("unbounded or partial batch response: status=%d bytes=%d writes=%d", w.Code, w.Body.Len(), b.writes)
			}
		})
	}
}

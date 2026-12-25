package api

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"strings"
	"testing"
)

func changesetBody(t *testing.T, ops ...string) (string, string) {
	t.Helper()
	var out bytes.Buffer
	outer := multipart.NewWriter(&out)
	var inner bytes.Buffer
	nested := multipart.NewWriter(&inner)
	for i, op := range ops {
		p, err := nested.CreatePart(changesetResponseHeader(fmt.Sprint(i + 1)))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(p, op); err != nil {
			t.Fatal(err)
		}
	}
	if err := nested.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := outer.CreatePart(textproto.MIMEHeader{"Content-Type": {mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": nested.Boundary()})}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Write(inner.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := outer.Close(); err != nil {
		t.Fatal(err)
	}
	return mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": outer.Boundary()}), out.String()
}

func changePost(path, body string) string {
	return "POST " + path + " HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + body
}

func changeDelete(path string) string { return "DELETE " + path + " HTTP/1.1\r\n\r\n" }

type changesetResult struct {
	id     string
	status int
	body   string
	header http.Header
}

func readChangesetResults(t *testing.T, resp *http.Response) (bool, []changesetResult) {
	t.Helper()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("%d: %s", resp.StatusCode, b)
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	outer := multipart.NewReader(resp.Body, params["boundary"])
	first, err := outer.NextRawPart()
	if err != nil {
		t.Fatal(err)
	}
	read := func(p *multipart.Part) changesetResult {
		t.Helper()
		if p.Header.Get("Content-Type") != "application/http" {
			t.Fatal(p.Header)
		}
		res, err := http.ReadResponse(bufio.NewReader(p), &http.Request{Method: "POST"})
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return changesetResult{p.Header.Get("Content-ID"), res.StatusCode, string(b), res.Header}
	}
	media, params, err := mime.ParseMediaType(first.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	var results []changesetResult
	success := media == "multipart/mixed"
	if success {
		nested := multipart.NewReader(first, params["boundary"])
		for {
			p, err := nested.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Fatal(err)
			}
			results = append(results, read(p))
		}
	} else {
		results = append(results, read(first))
	}
	if p, err := outer.NextRawPart(); err != io.EOF {
		t.Fatalf("extra batch part %v %v", p, err)
	}
	return success, results
}

func TestChangesetPreflight(t *testing.T) {
	h := New(testVerifier{}, &testStore{}, nil)
	post := changePost("customs("+rowID+")/links/$ref", `{"@odata.id":"http://example.com`+apiPath+`targets(`+otherID+`)" }`)
	for _, tc := range []struct {
		name, op string
		want     int
	}{
		{"unsupported GET", batchGET("WhoAmI"), 501},
		{"unsupported write", changePost("accounts", `{"name":"invalid"}`), 501},
		{"schema POST", changePost("EntityDefinitions", `{"LogicalName":"invalid"}`), 501},
		{"POST condition", strings.Replace(changePost("customs", `{}`), "Content-Type:", "If-None-Match: *\r\nContent-Type:", 1), 501},
		{"POST representation", strings.Replace(changePost("customs", `{}`), "Content-Type:", "Prefer: return=representation\r\nContent-Type:", 1), 501},
		{"POST query", changePost("customs?$select=id", `{}`), 400},
		{"POST null binding", changePost("customs", `{"parent@odata.bind":null}`), 400},
		{"POST Content-ID binding", changePost("customs", `{"parent@odata.bind":"$1"}`), 400},

		{"upsert null binding", "PATCH customs(" + rowID + ") HTTP/1.1\r\nIf-None-Match: null\r\nContent-Type: application/json\r\n\r\n" + `{"parent@odata.bind":null}`, 400},
		{"upsert unsupported condition", "PATCH customs(" + rowID + ") HTTP/1.1\r\nIf-None-Match: invalid\r\nContent-Type: application/json\r\n\r\n" + `{"name":"x"}`, 501},
		{"empty unconditional PATCH", "PATCH customs(" + rowID + ") HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{}", 400},
		{"property missing value", "PUT customs(" + rowID + ")/name HTTP/1.1\r\nContent-Type: application/json\r\n\r\n{}", 400},
		{"property create condition", "PUT customs(" + rowID + ")/name HTTP/1.1\r\nIf-None-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"value":"x"}`, 501},
		{"property query", "PUT customs(" + rowID + ")/name?$select=name HTTP/1.1\r\nContent-Type: application/json\r\n\r\n" + `{"value":"x"}`, 400},
		{"authorization override", strings.Replace(post, "Content-Type:", "Authorization: Bearer admin\r\nContent-Type:", 1), 400},
		{"foreign target", strings.Replace(post, "example.com", "outside.example", 1), 400},
		{"invalid payload", post + "\r\n" + batchGET("WhoAmI"), 400},
		{"content ID substitution", strings.Replace(post, "http://example.com"+apiPath+"targets("+otherID+")", "$1", 1), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, body := changesetBody(t, post, tc.op)
			w := batchRequest(h, "reader", "", media, body)
			if w.Code != tc.want {
				t.Fatalf("got %d want %d: %s", w.Code, tc.want, w.Body.String())
			}
		})
	}
	media, body := changesetBody(t, post, post)
	if w := batchRequest(h, "reader", "", media, strings.Replace(body, "Content-Id: 2", "Content-Id: 1", 1)); w.Code != 400 {
		t.Fatalf("duplicate content ID: %d %s", w.Code, w.Body.String())
	}
	if w := batchRequest(h, "reader", "", media, body); w.Code != 501 {
		t.Fatalf("backend missing transactional capability: %d %s", w.Code, w.Body.String())
	}
}

func TestContentIDBodyReferencesAreLimitedToEarlierCreatesInOneGroup(t *testing.T) {
	store := &mixedLargeStore{}
	h := New(testVerifier{}, store, nil)
	create := changePost("parents", `{"title":"parent"}`)
	binding := changePost("children", `{"parent@odata.bind":"$1"}`)
	for _, tc := range []struct {
		name   string
		groups []mixedTestGroup
	}{
		{"forward", []mixedTestGroup{{atomic: true, operations: []string{binding, create}}}},
		{"non-create", []mixedTestGroup{{atomic: true, operations: []string{"PATCH parents(" + rowID + ") HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"title":"updated"}`, binding}}}},
		{"missing", []mixedTestGroup{{atomic: true, operations: []string{create, strings.ReplaceAll(binding, "$1", "$9")}}}},
		{"self", []mixedTestGroup{{atomic: true, operations: []string{create, strings.ReplaceAll(binding, "$1", "$2")}}}},
		{"cross group", []mixedTestGroup{{atomic: true, operations: []string{create}}, {atomic: true, operations: []string{binding}}}},
		{"independent", []mixedTestGroup{{atomic: true, operations: []string{create}}, {operations: []string{binding}}}},
		{"encoded", []mixedTestGroup{{atomic: true, operations: []string{create, strings.ReplaceAll(binding, "$1", "%241")}}}},
		{"suffix", []mixedTestGroup{{atomic: true, operations: []string{create, strings.ReplaceAll(binding, "$1", "$1/other")}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, body := mixedBatchBody(t, tc.groups...)
			w := batchRequest(h, "admin", "", media, body)
			if w.Code != 400 || store.groups != 0 {
				t.Fatalf("invalid reference executed: %d %s groups=%d", w.Code, w.Body.String(), store.groups)
			}
		})
	}
}

func TestContentIDRequestTargetsAreStrictAndScoped(t *testing.T) {
	store := &mixedLargeStore{}
	h := New(testVerifier{}, store, nil)
	create := changePost("parents", `{"title":"parent"}`)
	patch := func(target string) string {
		return "PATCH " + target + " HTTP/1.1\r\nIf-Match: *\r\nContent-Type: application/json\r\n\r\n" + `{"title":"updated"}`
	}
	for _, tc := range []struct {
		name   string
		groups []mixedTestGroup
		status int
	}{
		{"forward", []mixedTestGroup{{atomic: true, operations: []string{patch("$2"), create}}}, 400},
		{"self", []mixedTestGroup{{atomic: true, operations: []string{patch("$1")}}}, 400},
		{"missing", []mixedTestGroup{{atomic: true, operations: []string{create, patch("$9")}}}, 400},
		{"prefix encoded", []mixedTestGroup{{atomic: true, operations: []string{create, patch("%241")}}}, 400},
		{"digit encoded", []mixedTestGroup{{atomic: true, operations: []string{create, patch("$%31")}}}, 400},
		{"absolute alias", []mixedTestGroup{{atomic: true, operations: []string{create, patch("http://example.com" + apiPath + "$1")}}}, 400},
		{"traversal", []mixedTestGroup{{atomic: true, operations: []string{create, patch("$1/../parents")}}}, 400},
		{"unsupported navigation", []mixedTestGroup{{atomic: true, operations: []string{create, patch("$1/name")}}}, 501},
		{"cross group", []mixedTestGroup{{atomic: true, operations: []string{create}}, {atomic: true, operations: []string{patch("$1")}}}, 400},
		{"independent", []mixedTestGroup{{atomic: true, operations: []string{create}}, {operations: []string{patch("$1")}}}, 400},
		{"create only deferred", []mixedTestGroup{{atomic: true, operations: []string{create, strings.Replace(patch("$1"), "If-Match: *", "If-None-Match: *", 1)}}}, 501},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, body := mixedBatchBody(t, tc.groups...)
			w := batchRequest(h, "admin", "", media, body)
			if w.Code != tc.status || store.groups != 0 {
				t.Fatalf("invalid deferred URI executed: %d %s groups=%d", w.Code, w.Body.String(), store.groups)
			}
		})
	}
}

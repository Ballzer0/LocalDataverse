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
	"net/textproto"
	"strings"
	"testing"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

type mixedTestGroup struct {
	atomic     bool
	operations []string
}

func mixedBatchBody(t *testing.T, groups ...mixedTestGroup) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	outer := multipart.NewWriter(&buf)
	for _, group := range groups {
		if !group.atomic {
			if len(group.operations) != 1 {
				t.Fatal("expected independent operation")
			}
			p, err := outer.CreatePart(changesetResponseHeader(""))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := io.WriteString(p, group.operations[0]); err != nil {
				t.Fatal(err)
			}
			continue
		}
		var inner bytes.Buffer
		nested := multipart.NewWriter(&inner)
		for i, op := range group.operations {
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
	}
	if err := outer.Close(); err != nil {
		t.Fatal(err)
	}
	return mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": outer.Boundary()}), buf.String()
}

type mixedTestResult struct {
	atomic  bool
	results []changesetResult
}

func readMixedResults(t *testing.T, resp *http.Response) []mixedTestResult {
	t.Helper()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("batch: %d %s", resp.StatusCode, b)
	}
	_, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil {
		t.Fatal(err)
	}
	outer := multipart.NewReader(resp.Body, params["boundary"])
	read := func(p *multipart.Part) changesetResult {
		t.Helper()
		res, err := http.ReadResponse(bufio.NewReader(p), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return changesetResult{p.Header.Get("Content-ID"), res.StatusCode, string(body), res.Header}
	}
	var results []mixedTestResult
	for {
		p, err := outer.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		media, params, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
		if err != nil {
			t.Fatal(err)
		}
		group := mixedTestResult{atomic: media == "multipart/mixed"}
		if group.atomic {
			nested := multipart.NewReader(p, params["boundary"])
			for {
				p, err := nested.NextRawPart()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				group.results = append(group.results, read(p))
			}
		} else {
			if media != "application/http" {
				t.Fatal(media)
			}
			group.results = []changesetResult{read(p)}
		}
		results = append(results, group)
	}
	return results
}

type mixedLargeStore struct {
	largeBatchStore
	groups int
}

func (s *mixedLargeStore) ApplyCustomMutations(_ context.Context, p security.Principal, changes []records.CustomMutation) ([]records.MutationResult, int, error) {
	if p.ID != adminID {
		return nil, 0, records.ErrForbidden
	}
	s.groups++
	return make([]records.MutationResult, len(changes)), -1, nil
}

func TestMixedBatchReadOverflowPreservesEarlierWrite(t *testing.T) {
	store := &mixedLargeStore{largeBatchStore: largeBatchStore{name: strings.Repeat("x", batchPartResponseLimit)}}
	h := New(testVerifier{}, store, nil)
	post := changePost("customs("+rowID+")/links/$ref", `{"@odata.id":"http://example.com`+apiPath+`targets(`+otherID+`)" }`)
	independent := func(op string) mixedTestGroup { return mixedTestGroup{operations: []string{op}} }
	media, body := mixedBatchBody(t, independent(post), independent(batchGET("accounts")), independent(post))
	for _, tc := range []struct {
		prefer string
		groups int
	}{
		{"", 1}, {"odata.continue-on-error", 2},
	} {
		store.groups = 0
		response := batchRequest(h, "admin", tc.prefer, media, body).Result()
		results := readMixedResults(t, response)
		response.Body.Close()
		if len(results) != tc.groups+1 || results[0].results[0].status != 204 ||
			results[1].results[0].status != 413 || store.groups != tc.groups {
			t.Fatalf("overflow after commit: %+v executed %d", results, store.groups)
		}
	}
}

func TestMixedBatchOperationLimitAcrossGroups(t *testing.T) {
	store := &mixedLargeStore{}
	h := New(testVerifier{}, store, nil)
	post := changePost("customs("+rowID+")/links/$ref", `{"@odata.id":"http://example.com`+apiPath+`targets(`+otherID+`)" }`)
	ops := make([]string, batchOperationLimit/2+1)
	for i := range ops {
		ops[i] = post
	}
	media, body := mixedBatchBody(t, mixedTestGroup{atomic: true, operations: ops}, mixedTestGroup{atomic: true, operations: ops})
	w := batchRequest(h, "admin", "odata.continue-on-error", media, body)
	if w.Code != 413 || store.groups != 0 {
		t.Fatalf("aggregate operation count: %d %s", w.Code, w.Body.String())
	}
}

type revokingBatchStore struct {
	mixedLargeStore
	lookups int
}

func (s *revokingBatchStore) Principal(ctx context.Context, oid string, groups []string) (security.Principal, error) {
	s.lookups++
	if s.lookups >= 3 {
		return security.Principal{}, records.ErrForbidden
	}
	return s.testStore.Principal(ctx, oid, groups)
}

func TestMixedBatchRefreshesPrincipalAtEachTransactionBoundary(t *testing.T) {
	store := &revokingBatchStore{}
	h := New(testVerifier{}, store, nil)
	post := changePost("customs("+rowID+")/links/$ref", `{"@odata.id":"http://example.com`+apiPath+`targets(`+otherID+`)" }`)
	media, body := mixedBatchBody(t, mixedTestGroup{atomic: true, operations: []string{post, post}}, mixedTestGroup{operations: []string{post}}, mixedTestGroup{operations: []string{post}})
	response := batchRequest(h, "admin", "odata.continue-on-error", media, body).Result()
	defer response.Body.Close()
	results := readMixedResults(t, response)
	if len(results) != 3 || !results[0].atomic || len(results[0].results) != 2 || results[1].results[0].status != 403 || results[2].results[0].status != 403 ||
		store.groups != 1 || store.lookups != 4 {
		t.Fatalf("unexpected group revocation results: %+v groups=%d lookups=%d", results, store.groups, store.lookups)
	}
}

// Response reservation never depends on record data or alternate-key
// lengths. Invalid store results cannot inject headers or emit a reserved ID.
func TestMutationSuccessReservationUsesOnlyCanonicalIDs(t *testing.T) {
	for _, atomic := range []bool{false, true} {
		group := batchGroup{atomic: atomic, changes: []changesetOperation{{contentID: "1", entitySet: strings.Repeat("a", 63)}}}
		if atomic {
			group.changes = append(group.changes, changesetOperation{contentID: "2", entitySet: "targets"}, changesetOperation{contentID: "3"})
		}
		planned, err := writeSuccess(group, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		results := make([]records.MutationResult, len(group.changes))
		results[0].RecordID = rowID
		if atomic {
			results[1].RecordID = otherID
		}
		actual, err := writeSuccess(group, results, false)
		if err != nil || len(actual.payload) != len(planned.payload) ||
			!strings.Contains(string(actual.payload), "("+rowID+")") || strings.Contains(string(actual.payload), reservedMutationID) {
			t.Fatalf("invalid response reservation: %s %v", actual.payload, err)
		}
		if atomic && !strings.Contains(string(actual.payload), "("+otherID+")") {
			t.Fatal("second canonical ID missing")
		}
		if _, err := writeSuccess(group, nil, false); err == nil {
			t.Fatal("missing committed identities accepted")
		}
		results[0].RecordID = "invalid\r\nInjected: header"
		if _, err := writeSuccess(group, results, false); err == nil {
			t.Fatal("invalid identity accepted")
		}
	}
}

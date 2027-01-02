package api

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"
)

// Independent reads use the normal authenticated router. Collection-reference
// changesets use an explicit shared store transaction.
const (
	batchRequestLimit      = 4 << 20
	batchResponseLimit     = 16 << 20
	batchPartResponseLimit = 4 << 20
	batchOperationLimit    = 1000
	batchURLLimit          = 65536
)

var batchURIScheme = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

var errBatchUnsupported = errors.New("Unsupported batch operation or changeset shape.")
var errBatchSize = errors.New("Batch size limit exceeded.")
var errBatchInvalid = errors.New("Invalid multipart batch request.")

func (s *server) serveBatch(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		unsupported(w, "POST")
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		problem(w, 400, "Batch query options are not supported.")
		return
	}
	continueOnError := false
	if prefer := r.Header.Values("Prefer"); len(prefer) != 0 {
		if len(prefer) != 1 || !strings.EqualFold(strings.TrimSpace(prefer[0]), "odata.continue-on-error") {
			problem(w, 400, "Unsupported batch preference.")
			return
		}
		continueOnError = true
	}
	groups, err := parseBatch(w, r)
	if err != nil {
		switch {
		case errors.Is(err, errBatchUnsupported):
			problem(w, 501, err.Error())
		case errors.Is(err, errBatchSize):
			problem(w, 413, err.Error())
		default:
			problem(w, 400, errBatchInvalid.Error())
		}
		return
	}

	var requests []*http.Request
	for _, group := range groups {
		if group.read == nil {
			s.serveMixedBatch(w, r, groups, continueOnError)
			return
		}
		requests = append(requests, group.read)
	}

	// A complete envelope is validated before its first operation runs.
	// Buffer only bounded responses. No mutation can be committed on an
	// envelope that later fails the response-size limit.
	output := &boundedBatchBuffer{limit: batchResponseLimit}
	writer := multipart.NewWriter(output)
	for _, inner := range requests {
		if r.Context().Err() != nil {
			return
		}
		response := &batchResponseWriter{
			header: make(http.Header),
			body:   boundedBatchBuffer{limit: batchPartResponseLimit},
		}
		s.ServeHTTP(response, inner)
		if response.body.exceeded {
			problem(w, 413, "Batch operation response size limit exceeded.")
			return
		}
		if response.status == 0 {
			response.status = http.StatusOK
		}
		part, err := writer.CreatePart(textproto.MIMEHeader{
			"Content-Type":              {"application/http"},
			"Content-Transfer-Encoding": {"binary"},
		})
		if err == nil {
			err = response.writeHTTP(part)
		}
		if err != nil {
			problem(w, 413, "Batch response size limit exceeded.")
			return
		}
		if response.status >= 400 && !continueOnError {
			break
		}
	}
	if err := writer.Close(); err != nil {
		problem(w, 413, "Batch response size limit exceeded.")
		return
	}
	if continueOnError {
		w.Header().Set("Preference-Applied", "odata.continue-on-error")
	}
	w.Header().Set("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": writer.Boundary()}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(output.buf.Bytes())
}

func parseBatch(w http.ResponseWriter, outer *http.Request) ([]batchGroup, error) {
	if len(outer.Header.Values("Content-Type")) != 1 {
		return nil, errBatchInvalid
	}
	media, params, err := mime.ParseMediaType(outer.Header.Get("Content-Type"))
	if err != nil || media != "multipart/mixed" || len(params) != 1 || params["boundary"] == "" {
		return nil, errBatchInvalid
	}
	// Reuse the standard library's MIME boundary validation, including length.
	if err := multipart.NewWriter(io.Discard).SetBoundary(params["boundary"]); err != nil {
		return nil, errBatchInvalid
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, outer.Body, batchRequestLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, errBatchSize
		}
		return nil, errBatchInvalid
	}
	reader := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	var groups []batchGroup
	operations := 0
	for {
		part, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errBatchInvalid
		}
		if operations >= batchOperationLimit {
			return nil, errBatchSize
		}
		media, _, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
		if err != nil || len(part.Header.Values("Content-Type")) != 1 {
			return nil, errBatchInvalid
		}
		if media == "multipart/mixed" {
			changeset, err := parseMutationChangeset(outer, part)
			if err != nil {
				return nil, err
			}
			for _, op := range changeset {
				operations += op.change.WorkUnits()
			}
			if operations > batchOperationLimit {
				return nil, errBatchSize
			}
			groups = append(groups, batchGroup{atomic: true, changes: changeset})
			continue
		}
		if media != "application/http" || len(part.Header.Values("Content-Transfer-Encoding")) != 1 ||
			!strings.EqualFold(part.Header.Get("Content-Transfer-Encoding"), "binary") {
			return nil, errBatchInvalid
		}
		for name := range part.Header {
			if name != "Content-Type" && name != "Content-Transfer-Encoding" {
				return nil, errBatchInvalid
			}
		}
		body, err := io.ReadAll(part)
		if err != nil {
			return nil, errBatchInvalid
		}
		operations++
		if bytes.HasPrefix(body, []byte("GET ")) {
			inner, err := parseBatchOperation(outer, body, false)
			if err != nil {
				return nil, err
			}
			groups = append(groups, batchGroup{read: inner})
		} else {
			operation, err := parseBatchMutation(outer, body, "", nil)
			if err != nil {
				return nil, err
			}
			operations += operation.change.WorkUnits() - 1
			if operations > batchOperationLimit {
				return nil, errBatchSize
			}
			groups = append(groups, batchGroup{changes: []changesetOperation{operation}})
		}
	}
	if len(groups) == 0 {
		return nil, errBatchInvalid
	}
	return groups, nil
}

func parseBatchOperation(outer *http.Request, body []byte, mutation bool) (*http.Request, error) {
	line, headers, found := bytes.Cut(body, []byte("\r\n"))
	if !found {
		return nil, errBatchInvalid
	}
	method, target, version := splitBatchRequestLine(string(line))
	if target == "" || version != "HTTP/1.1" {
		return nil, errBatchInvalid
	}
	if (!mutation && method != http.MethodGet) || (mutation && method != http.MethodPost && method != http.MethodDelete && method != http.MethodPatch && method != http.MethodPut) {
		return nil, errBatchUnsupported
	}
	if len(target) > batchURLLimit {
		return nil, errBatchSize
	}
	// Accept same-origin absolute, origin-form or service-relative URLs.
	// Never resolve through DNS, a proxy, or a redirect.
	if batchURIScheme.MatchString(target) {
		lower := strings.ToLower(target)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
			return nil, errBatchInvalid
		}
	} else if !strings.HasPrefix(target, "/") {
		target = base + target
	}
	if strings.HasPrefix(target, "//") || strings.ContainsAny(target, "#\\") {
		return nil, errBatchInvalid
	}
	// Read the original header names as well: net/http discards Host and
	// may normalize transfer-related headers. Reject them before that
	// normalization can hide an unsupported input.
	wireHeader, err := textproto.NewReader(bufio.NewReader(bytes.NewReader(headers))).ReadMIMEHeader()
	if err != nil {
		return nil, errBatchInvalid
	}
	for name := range wireHeader {
		switch name {
		case "Host":
			if len(wireHeader.Values(name)) != 1 || !strings.EqualFold(wireHeader.Get(name), outer.Host) {
				return nil, errBatchInvalid
			}
		case "Accept", "Content-Type", "Content-Length", "Odata-Version", "Odata-Maxversion",
			"Prefer", "If-None-Match", "If-Match", "If-Modified-Since", "If-Unmodified-Since":
		default:
			return nil, errBatchInvalid
		}
	}
	reader := bufio.NewReader(io.MultiReader(strings.NewReader(method+" "+target+" HTTP/1.1\r\n"), bytes.NewReader(headers)))
	inner, err := http.ReadRequest(reader)
	if err != nil {
		return nil, errBatchInvalid
	}
	defer inner.Body.Close()
	if len(inner.TransferEncoding) != 0 || len(inner.Trailer) != 0 {
		return nil, errBatchInvalid
	}
	// MIME framing carries the payload even when the inner HTTP message
	// omits Content-Length (as in Dataverse examples).
	payload, err := io.ReadAll(inner.Body)
	if err != nil {
		return nil, errBatchInvalid
	}
	trailing, err := io.ReadAll(reader)
	if err != nil {
		return nil, errBatchInvalid
	}
	hasPayload := method == http.MethodPost || method == http.MethodPatch || method == http.MethodPut
	if hasPayload && len(wireHeader.Values("Content-Length")) == 0 {
		payload = trailing
	} else if len(trailing) != 0 {
		return nil, errBatchInvalid
	}
	if !hasPayload && len(payload) != 0 {
		return nil, errBatchInvalid
	}
	if inner.URL.IsAbs() {
		scheme := "http"
		if outer.TLS != nil {
			scheme = "https"
		}
		if !strings.EqualFold(inner.URL.Host, outer.Host) || inner.URL.Scheme != scheme || inner.URL.User != nil {
			return nil, errBatchInvalid
		}
	}
	if inner.Host != "" && !strings.EqualFold(inner.Host, outer.Host) {
		return nil, errBatchInvalid
	}
	path := inner.URL.Path
	if !strings.HasPrefix(path, base) || strings.TrimPrefix(path, base) == "$batch" || strings.ContainsAny(path, "\\\r\n\x00") {
		return nil, errBatchInvalid
	}
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return nil, errBatchInvalid
		}
	}
	inner.Header.Set("Authorization", outer.Header.Get("Authorization"))
	inner.URL.Scheme, inner.URL.Host = "", ""
	inner.Host = outer.Host
	inner.RequestURI = inner.URL.RequestURI()
	inner.Body = io.NopCloser(bytes.NewReader(payload))
	inner.ContentLength = int64(len(payload))
	inner.TLS = outer.TLS
	return inner.WithContext(outer.Context()), nil
}

func splitBatchRequestLine(line string) (string, string, string) {
	parts := strings.Split(line, " ")
	if len(parts) != 3 {
		return "", "", ""
	}
	return parts[0], parts[1], parts[2]
}

type boundedBatchBuffer struct {
	buf      bytes.Buffer
	limit    int
	exceeded bool
}

func (b *boundedBatchBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.buf.Len() || b.exceeded {
		b.exceeded = true
		return 0, errBatchSize
	}
	return b.buf.Write(p)
}

// Do not embed bytes.Buffer in a response writer: all writes (including
// io.WriteString) must pass the size limit.
type batchResponseWriter struct {
	header http.Header
	status int
	body   boundedBatchBuffer
}

func (w *batchResponseWriter) Header() http.Header { return w.header }
func (w *batchResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *batchResponseWriter) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	return w.body.Write(p)
}
func (w *batchResponseWriter) writeHTTP(out io.Writer) error {
	if _, err := fmt.Fprintf(out, "HTTP/1.1 %d %s\r\n", w.status, http.StatusText(w.status)); err != nil {
		return err
	}
	if w.status != http.StatusNotModified && w.status != http.StatusNoContent {
		w.header.Set("Content-Length", fmt.Sprint(w.body.buf.Len()))
	}
	if err := w.header.Write(out); err != nil {
		return err
	}
	if _, err := io.WriteString(out, "\r\n"); err != nil {
		return err
	}
	_, err := out.Write(w.body.buf.Bytes())
	return err
}

package api

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"regexp"
	"strings"

	"github.com/Ballzer0/LocalDataverse/internal/records"
	"github.com/Ballzer0/LocalDataverse/internal/security"
)

type changesetOperation struct {
	contentID string
	change    records.CollectionReferenceChange
}

var changesetContentID = regexp.MustCompile(`^[0-9]{1,16}$`)

// A deliberately narrow atomic slice. A batch may contain exactly one
// changeset of collection-reference POSTs and targeted DELETEs. Reject
// mixed envelopes before any execution; Content-ID URI substitution is
// not supported.
func parseReferenceChangeset(outer *http.Request, part *multipart.Part) ([]changesetOperation, error) {
	_, params, err := mime.ParseMediaType(part.Header.Get("Content-Type"))
	if err != nil || len(part.Header) != 1 || len(params) != 1 ||
		multipart.NewWriter(io.Discard).SetBoundary(params["boundary"]) != nil {
		return nil, errBatchInvalid
	}
	reader := multipart.NewReader(part, params["boundary"])
	var changes []changesetOperation
	ids := make(map[string]bool)
	for {
		p, err := reader.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errBatchInvalid
		}
		if len(changes) >= batchOperationLimit {
			return nil, errBatchSize
		}
		media, _, err := mime.ParseMediaType(p.Header.Get("Content-Type"))
		if err != nil || len(p.Header.Values("Content-Type")) != 1 {
			return nil, errBatchInvalid
		}
		if media == "multipart/mixed" {
			return nil, errBatchUnsupported
		}
		id := p.Header.Get("Content-ID")
		if media != "application/http" || len(p.Header) != 3 ||
			len(p.Header.Values("Content-Transfer-Encoding")) != 1 || !strings.EqualFold(p.Header.Get("Content-Transfer-Encoding"), "binary") ||
			len(p.Header.Values("Content-ID")) != 1 || !changesetContentID.MatchString(id) || ids[id] {
			return nil, errBatchInvalid
		}
		ids[id] = true
		raw, err := io.ReadAll(p)
		if err != nil {
			return nil, errBatchInvalid
		}
		req, err := parseBatchOperation(outer, raw, true)
		if err != nil {
			return nil, err
		}
		path := strings.TrimPrefix(req.URL.Path, base)
		source, nav, child, ok := customReferencePath(path)
		if !ok {
			return nil, errBatchUnsupported
		}
		for _, name := range []string{"If-Match", "If-None-Match", "If-Unmodified-Since", "If-Modified-Since"} {
			if len(req.Header.Values(name)) > 0 && !isReferenceCondition(req, path, name) {
				return nil, errBatchUnsupported
			}
		}
		check := &batchResponseWriter{header: make(http.Header), body: boundedBatchBuffer{limit: batchPartResponseLimit}}
		target, collection, ok := decodeCustomReference(check, req, child)
		if !ok {
			return nil, errBatchInvalid
		}
		if !collection || target == nil {
			return nil, errBatchUnsupported
		}
		changes = append(changes, changesetOperation{id, records.CollectionReferenceChange{
			Source: source, Navigation: nav, Target: *target, Remove: req.Method == http.MethodDelete,
		}})
	}
	if len(changes) == 0 {
		return nil, errBatchUnsupported
	}
	return changes, nil
}

func (s *server) serveReferenceChangeset(w http.ResponseWriter, r *http.Request, p security.Principal, ops []changesetOperation, continueOnError bool) {
	writer, ok := s.records.(records.CollectionReferenceChangesetWriter)
	if !ok {
		problem(w, 501, "Atomic collection reference changesets are not enabled.")
		return
	}
	changes := make([]records.CollectionReferenceChange, len(ops))
	for i, op := range ops {
		changes[i] = op.change
	}

	// Build the bounded success response before committing. Only empty 204
	// successes with fixed headers and bounded Content-IDs are possible.
	buf := &boundedBatchBuffer{limit: batchResponseLimit}
	outer := multipart.NewWriter(buf)
	// Build the nested response first, then write its known boundary.
	nestedBuf := &boundedBatchBuffer{limit: batchResponseLimit}
	nested := multipart.NewWriter(nestedBuf)
	for _, op := range ops {
		part, err := nested.CreatePart(changesetResponseHeader(op.contentID))
		if err != nil {
			problem(w, 413, errBatchSize.Error())
			return
		}
		response := changesetResponse()
		response.WriteHeader(http.StatusNoContent)
		if err := response.writeHTTP(part); err != nil {
			problem(w, 413, errBatchSize.Error())
			return
		}
	}
	if err := nested.Close(); err != nil {
		problem(w, 413, errBatchSize.Error())
		return
	}
	part, err := outer.CreatePart(textproto.MIMEHeader{"Content-Type": {mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": nested.Boundary()})}})
	if err == nil {
		_, err = part.Write(nestedBuf.buf.Bytes())
	}
	if err == nil {
		err = outer.Close()
	}
	if err != nil {
		problem(w, 413, errBatchSize.Error())
		return
	}

	index, failure := writer.ChangeCustomCollectionReferences(r.Context(), p, changes)
	if failure != nil {
		// The store has rolled back the entire group. Return the single
		// failing response, never a success-looking prefix.
		buf = &boundedBatchBuffer{limit: batchResponseLimit}
		outer = multipart.NewWriter(buf)
		id := ""
		if index >= 0 && index < len(ops) {
			id = ops[index].contentID
		}
		part, err := outer.CreatePart(changesetResponseHeader(id))
		response := changesetResponse()
		operationProblem(response, failure)
		if err == nil {
			err = response.writeHTTP(part)
		}
		if err == nil {
			err = outer.Close()
		}
		if err != nil {
			problem(w, 500, "Changeset failed.")
			return
		}
	}
	if continueOnError {
		w.Header().Set("Preference-Applied", "odata.continue-on-error")
	}
	w.Header().Set("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": outer.Boundary()}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buf.buf.Bytes())
}

func changesetResponseHeader(id string) textproto.MIMEHeader {
	h := textproto.MIMEHeader{"Content-Type": {"application/http"}, "Content-Transfer-Encoding": {"binary"}}
	if id != "" {
		h.Set("Content-ID", id)
	}
	return h
}

func changesetResponse() *batchResponseWriter {
	return &batchResponseWriter{header: http.Header{
		"Cache-Control":          {"no-store"},
		"X-Content-Type-Options": {"nosniff"},
		"Odata-Version":          {"4.0"},
	}, body: boundedBatchBuffer{limit: batchPartResponseLimit}}
}

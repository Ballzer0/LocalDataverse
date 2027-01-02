package api

import (
	"mime"
	"mime/multipart"
	"net/http"
	"net/textproto"

	"github.com/Ballzer0/LocalDataverse/internal/records"
)

type batchGroup struct {
	read    *http.Request
	atomic  bool
	changes []changesetOperation
}

type batchPartResult struct {
	header  textproto.MIMEHeader
	payload []byte
	failed  bool
}

// Reserve worst-case bounded output before executing any write. Each inner
// response is independently capped, including its HTTP headers. Reserve
// a further 1 KiB per outer part for its generated MIME framing.
const mixedReadWireLimit = batchPartResponseLimit + 4096
const mixedWriteWireLimit = 4096
const batchMIMEOverhead = 1024

func encodeBatchHTTP(id string, response *batchResponseWriter, limit int) (batchPartResult, error) {
	if response.status == 0 {
		response.status = http.StatusOK
	}
	buf := &boundedBatchBuffer{limit: limit}
	err := response.writeHTTP(buf)
	return batchPartResult{changesetResponseHeader(id), buf.buf.Bytes(), response.status >= 400}, err
}

// A fixed-length GUID placeholder gives an exact pre-execution bound.
// The committed, typed IDs have the same encoded size; no user data
// from an alternate key or record value is placed into response headers.
const reservedMutationID = "00000000-0000-0000-0000-000000000000"

func mutationWireLimit(op changesetOperation) int {
	if bulk := op.change.CreateMultiple; bulk != nil {
		return mixedWriteWireLimit + 39*len(bulk.Targets)
	}
	return mixedWriteWireLimit
}

func writeSuccess(group batchGroup, results []records.MutationResult, reserve bool) (batchPartResult, error) {
	if !reserve && len(results) != len(group.changes) {
		return batchPartResult{}, errBatchInvalid
	}
	responseFor := func(i int) (*batchResponseWriter, error) {
		op := group.changes[i]
		response := changesetResponse()
		if bulk := op.change.CreateMultiple; bulk != nil {
			ids := make([]string, len(bulk.Targets))
			if reserve {
				for j := range ids {
					ids[j] = reservedMutationID
				}
			} else {
				ids = results[i].RecordIDs
			}
			if !validBulkIDs(ids, len(bulk.Targets)) {
				return nil, errBatchInvalid
			}
			writeCreateMultipleResult(response, ids)
			return response, nil
		}
		if op.entitySet != "" {
			id := reservedMutationID
			if !reserve {
				id = results[i].RecordID
				if !guid.MatchString(id) {
					return nil, errBatchInvalid
				}
			}
			response.Header().Set("OData-EntityId", base+op.entitySet+"("+id+")")
		}
		response.WriteHeader(http.StatusNoContent)
		return response, nil
	}
	if !group.atomic {
		response, err := responseFor(0)
		if err != nil {
			return batchPartResult{}, err
		}
		return encodeBatchHTTP("", response, mutationWireLimit(group.changes[0]))
	}
	limit := 0
	for _, op := range group.changes {
		limit += mutationWireLimit(op)
	}
	buf := &boundedBatchBuffer{limit: limit}
	nested := multipart.NewWriter(buf)
	for i, op := range group.changes {
		response, err := responseFor(i)
		if err != nil {
			return batchPartResult{}, err
		}
		part, err := nested.CreatePart(changesetResponseHeader(op.contentID))
		if err == nil {
			err = response.writeHTTP(part)
		}
		if err != nil {
			return batchPartResult{}, err
		}
	}
	if err := nested.Close(); err != nil {
		return batchPartResult{}, err
	}
	return batchPartResult{header: textproto.MIMEHeader{"Content-Type": {mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": nested.Boundary()})}}, payload: buf.buf.Bytes()}, nil
}

func prepareMixedBatch(groups []batchGroup) ([]batchPartResult, error) {
	// Include the final closing delimiter. The largest possible result of
	// a write group is its prebuilt success or one bounded error part.
	reserve := batchMIMEOverhead
	prepared := make([]batchPartResult, len(groups))
	for i, group := range groups {
		if group.read != nil {
			reserve += mixedReadWireLimit + batchMIMEOverhead
		} else {
			result, err := writeSuccess(group, nil, true)
			if err != nil {
				return nil, err
			}
			prepared[i] = result
			budget := len(result.payload)
			if budget < mixedWriteWireLimit {
				budget = mixedWriteWireLimit
			}
			reserve += budget + batchMIMEOverhead
		}
		if reserve > batchResponseLimit {
			return nil, errBatchSize
		}
	}
	return prepared, nil
}

func (s *server) serveMixedBatch(w http.ResponseWriter, r *http.Request, groups []batchGroup, continueOnError bool) {
	writer, ok := s.records.(records.CustomMutationChangesetWriter)
	if !ok {
		problem(w, 501, "Custom batch mutations are not enabled.")
		return
	}
	prepared, err := prepareMixedBatch(groups)
	if err != nil {
		problem(w, 413, errBatchSize.Error())
		return
	}

	output := &boundedBatchBuffer{limit: batchResponseLimit}
	mimeWriter := multipart.NewWriter(output)
	for i, group := range groups {
		if r.Context().Err() != nil {
			return
		}
		result := prepared[i]
		if group.read != nil {
			response := &batchResponseWriter{header: make(http.Header), body: boundedBatchBuffer{limit: batchPartResponseLimit}}
			s.ServeHTTP(response, group.read)
			result, err = encodeBatchHTTP("", response, mixedReadWireLimit)
			if response.body.exceeded || err != nil {
				response = changesetResponse()
				problem(response, 413, "Batch operation response size limit exceeded.")
				result, err = encodeBatchHTTP("", response, mixedWriteWireLimit)
			}
		} else {
			// Resolve the same outer bearer again at the group boundary.
			// A revocation between independent operations is therefore
			// observed; one atomic group keeps a single policy snapshot.
			authResponse := changesetResponse()
			principal, authenticated := s.authenticate(authResponse, r)
			if !authenticated {
				result, err = encodeBatchHTTP("", authResponse, mixedWriteWireLimit)
			} else {
				changes := make([]records.CustomMutation, len(group.changes))
				for j, op := range group.changes {
					changes[j] = op.change
				}
				committed, index, failure := writer.ApplyCustomMutations(r.Context(), principal, changes)
				if failure != nil {
					id := ""
					if index >= 0 && index < len(group.changes) {
						id = group.changes[index].contentID
					}
					response := changesetResponse()
					operationProblem(response, failure)
					result, err = encodeBatchHTTP(id, response, mixedWriteWireLimit)
				} else {
					result, err = writeSuccess(group, committed, false)
					// A committed transaction cannot roll back because response
					// encoding failed. Report an explicit server error instead.
					if err != nil || len(result.payload) > len(prepared[i].payload) {
						response := changesetResponse()
						problem(response, 500, "Mutation group committed but its response could not be encoded.")
						result, err = encodeBatchHTTP("", response, mixedWriteWireLimit)
					}
				}
			}
		}
		// All encoder and framing budgets were reserved pre-execution;
		// only fixed, locally generated MIME and error headers reach here.
		if err == nil {
			part, e := mimeWriter.CreatePart(result.header)
			err = e
			if err == nil {
				_, err = part.Write(result.payload)
			}
		}
		if err != nil {
			problem(w, 500, "Batch response could not be encoded.")
			return
		}
		if result.failed && !continueOnError {
			break
		}
	}
	if err := mimeWriter.Close(); err != nil {
		problem(w, 500, "Batch response could not be encoded.")
		return
	}
	if continueOnError {
		w.Header().Set("Preference-Applied", "odata.continue-on-error")
	}
	w.Header().Set("Content-Type", mime.FormatMediaType("multipart/mixed", map[string]string{"boundary": mimeWriter.Boundary()}))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(output.buf.Bytes())
}

package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"unicode/utf8"
)

// Keep verification separate from the ordinary, retrying exec operation.
// No scheduler caller until intent, authorization and result fencing exist.
type verificationSandbox struct{ *httpTeamSandbox }

func (b verificationSandbox) verifyCommand(ctx context.Context, id string, req sandboxExecRequest) (commandEvidence, error) {
	var result commandEvidence
	if b.httpTeamSandbox == nil || b.client == nil || !checkSandboxID.MatchString(id) {
		return result, errCheckReceipt
	}
	client := *b.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	raw, err := json.Marshal(req)
	if err != nil {
		return result, errCheckReceipt
	}
	// Do not give the transport a rewindable request body.
	c := httpTeamSandbox{client: &client}
	var reply json.RawMessage
	if err := c.do(ctx, http.MethodPost, sandboxPath(id)+"/exec-once", nil, io.NopCloser(bytes.NewReader(raw)), "application/json", "", &reply); err != nil {
		return result, errCheckReceipt
	}
	return decodeCheckReceipt(reply)
}

var errCheckReceipt = errors.New("unconfirmed sandbox verification")

// Require the complete closed response. Ignore output content after
// validation, and reject duplicate properties even if their values agree.
func decodeCheckReceipt(raw []byte) (commandEvidence, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	bad := commandEvidence{}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') || !utf8.Valid(raw) {
		return bad, errCheckReceipt
	}
	var result commandEvidence
	var stdout, stderr *string
	var truncated *bool
	var duration *int64
	fields := map[string]any{"exit_code": &result.Exit, "timed_out": &result.Timeout, "stdout": &stdout, "stderr": &stderr, "truncated": &truncated, "duration_ms": &duration}
	for dec.More() {
		tok, err := dec.Token()
		name, ok := tok.(string)
		if !ok || err != nil || fields[name] == nil || dec.Decode(fields[name]) != nil {
			return bad, errCheckReceipt
		}
		delete(fields, name)
	}
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') || len(fields) != 0 || stdout == nil || stderr == nil || truncated == nil || duration == nil || *duration < 0 || result.Exit == nil || result.Timeout == nil || utf8.RuneCountInString(*stdout) > 65536 || utf8.RuneCountInString(*stderr) > 65536 {
		return bad, errCheckReceipt
	}
	if _, err := dec.Token(); err != io.EOF {
		return bad, errCheckReceipt
	}
	return result, nil
}

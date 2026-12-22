package sandbox

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	protocol "k8s.io/apimachinery/pkg/util/remotecommand"
	transportspdy "k8s.io/client-go/transport/spdy"
	"sigs.k8s.io/json"
)

// The ordinary remotecommand decoder infers success from an empty error
// stream. A dropped SPDY connection can produce the same EOF. Interpose on
// only this stream and require an explicit structured status before EOF.
var errMissingStatus = errors.New("unconfirmed Kubernetes command status")

type checkedUpgrade struct{ transportspdy.Upgrader }

func (u checkedUpgrade) NewConnection(res *http.Response) (httpstream.Connection, error) {
	// Construct the underlying connection first so a rejected upgrade
	// cannot strand a hijacked socket. Never log server response bodies.
	conn, err := u.Upgrader.NewConnection(res)
	if err != nil {
		if res.StatusCode != http.StatusSwitchingProtocols {
			return nil, upgradeStatus(res.StatusCode)
		}
		return nil, err
	}
	switch res.Header.Get(httpstream.HeaderProtocolVersion) {
	case protocol.StreamProtocolV4Name, protocol.StreamProtocolV5Name:
	default:
		_ = conn.Close()
		return nil, errLegacyProtocol
	}
	return checkedConnection{conn}, nil
}

type checkedConnection struct{ httpstream.Connection }

func (c checkedConnection) CreateStream(h http.Header) (httpstream.Stream, error) {
	s, err := c.Connection.CreateStream(h)
	if err != nil || h.Get(corev1.StreamType) != corev1.StreamTypeError {
		return s, err
	}
	return &checkedStatus{Stream: s}, nil
}

type checkedStatus struct {
	httpstream.Stream
	body *bytes.Reader
}

func (s *checkedStatus) Read(p []byte) (int, error) {
	if s.body == nil {
		const limit = 64 << 10
		raw, err := io.ReadAll(io.LimitReader(s.Stream, limit+1))
		if err != nil || len(raw) > limit || !validCommandStatus(raw) {
			return 0, errMissingStatus
		}
		s.body = bytes.NewReader(raw)
	}
	return s.body.Read(p)
}

func validCommandStatus(raw []byte) bool {
	var status metav1.Status
	if violations, err := json.UnmarshalStrict(raw, &status); err != nil || len(violations) != 0 {
		return false
	}
	if status.Status == metav1.StatusSuccess {
		return status.Reason == "" && status.Details == nil && (status.Code == 0 || status.Code == 200)
	}
	if status.Status != metav1.StatusFailure || status.Reason != protocol.NonZeroExitCodeReason || status.Details == nil || len(status.Details.Causes) != 1 {
		return false
	}
	cause := status.Details.Causes[0]
	code, err := strconv.ParseUint(cause.Message, 10, 8)
	return cause.Type == protocol.ExitCodeCauseType && err == nil && code > 0
}

var errLegacyProtocol = errors.New("unsupported verification stream protocol")

type upgradeStatus int

func (s upgradeStatus) Error() string { return "upgrade_http_" + strconv.Itoa(int(s)) }
func verificationCause(err error) string {
	var status upgradeStatus
	switch {
	case errors.As(err, &status):
		return status.Error()
	case errors.Is(err, errLegacyProtocol):
		return "unsupported_protocol"
	case errors.Is(err, errMissingStatus):
		return "missing_status"
	default:
		return "unconfirmed_execution"
	}
}

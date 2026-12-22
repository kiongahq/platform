package sandbox

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/httpstream"
	"k8s.io/apimachinery/pkg/util/httpstream/spdy"
	protocol "k8s.io/apimachinery/pkg/util/remotecommand"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	"sigs.k8s.io/json"
)

// The ordinary remotecommand decoder infers success from an empty error
// stream. A dropped SPDY connection can produce the same EOF. Interpose on
// only this stream and require an explicit structured status before EOF.
var errMissingStatus = errors.New("unconfirmed Kubernetes command status")

// One transport per verification. Keep Kubernetes proxy, TLS and credential
// handling, but own the socket from Dial through the end of the command.
// The standard SPDY round tripper hides the socket even on failed upgrades.
type checkedUpgrade struct {
	refused   int
	dialer    *spdy.SpdyRoundTripper
	attempted atomic.Bool
	missing   atomic.Bool
	socket    net.Conn
}

type verificationExecutor struct {
	remotecommand.Executor
	upgrade *checkedUpgrade
	started atomic.Bool
}

func newVerificationExecutor(config *rest.Config, target *url.URL) (remotecommand.Executor, error) {
	tlsConfig, err := rest.TLSConfigFor(config)
	if err != nil {
		return nil, err
	}
	proxy := config.Proxy
	if proxy == nil {
		proxy = http.ProxyFromEnvironment
	}
	// Never bypass an operator's proxy. The pinned CONNECT path has no
	// bounded handshake or reliable failure cleanup. Decline before dialing.
	dialer, err := spdy.NewRoundTripperWithProxy(tlsConfig, func(req *http.Request) (*url.URL, error) {
		endpoint, err := proxy(req)
		if err != nil || endpoint != nil {
			return nil, errors.New("verification requires a direct Kubernetes connection")
		}
		return nil, nil
	})
	if err != nil {
		return nil, err
	}
	u := &checkedUpgrade{dialer: dialer}
	transport, err := rest.HTTPWrappersForConfig(config, u)
	if err != nil {
		return nil, err
	}
	executor, err := remotecommand.NewSPDYExecutorRejectRedirects(transport, u, http.MethodPost, target)
	if err != nil {
		return nil, err
	}
	return &verificationExecutor{Executor: executor, upgrade: u}, nil
}

func (e *verificationExecutor) Stream(opts remotecommand.StreamOptions) error {
	return e.StreamWithContext(context.Background(), opts)
}
func (e *verificationExecutor) StreamWithContext(ctx context.Context, opts remotecommand.StreamOptions) error {
	if e.started.Swap(true) {
		return errMissingStatus
	}
	defer func() {
		if e.upgrade.socket != nil {
			_ = e.upgrade.socket.Close()
		}
	}()
	err := e.Executor.StreamWithContext(ctx, opts)
	// client-go can flatten the stream error to a formatted string.
	if e.upgrade.refused != 0 {
		return upgradeStatus(e.upgrade.refused)
	}
	if e.upgrade.missing.Load() {
		return errMissingStatus
	}
	return err
}

type bufferedSocket struct {
	net.Conn
	reader *bufio.Reader
}

func (s *bufferedSocket) Read(p []byte) (int, error) { return s.reader.Read(p) }

func (u *checkedUpgrade) RoundTrip(req *http.Request) (*http.Response, error) {
	if u.attempted.Swap(true) {
		return nil, errMissingStatus
	}
	r := req.Clone(req.Context())
	r.Header.Set(httpstream.HeaderConnection, httpstream.HeaderUpgrade)
	r.Header.Set(httpstream.HeaderUpgrade, spdy.HeaderSpdy31)
	// Dial also sends the upgrade request. Do not issue another POST.
	socket, err := u.dialer.Dial(r)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(req.Context(), func() { _ = socket.Close() })
	defer stop()
	limited := &io.LimitedReader{R: socket, N: 1 << 20}
	reader := bufio.NewReader(limited)
	u.socket = &bufferedSocket{socket, reader}
	resp, err := http.ReadResponse(reader, r)
	if err != nil {
		return nil, err
	}
	limited.N = math.MaxInt64
	if resp.StatusCode != http.StatusSwitchingProtocols {
		u.refused = resp.StatusCode
		_ = socket.Close()
		_ = resp.Body.Close()
		// Let the normal credential wrappers observe 401 without exposing
		// the response body or leaving its socket open.
		resp.Body = http.NoBody
		resp.ContentLength = 0
	}
	return resp, nil
}

func (u *checkedUpgrade) NewConnection(res *http.Response) (httpstream.Connection, error) {
	if res.StatusCode != http.StatusSwitchingProtocols {
		return nil, upgradeStatus(res.StatusCode)
	}
	upgrade := false
	for _, line := range res.Header.Values(httpstream.HeaderConnection) {
		for _, token := range strings.Split(line, ",") {
			if strings.EqualFold(strings.TrimSpace(token), httpstream.HeaderUpgrade) {
				upgrade = true
			}
		}
	}
	if u.socket == nil || len(res.Header.Values(httpstream.HeaderProtocolVersion)) != 1 || !upgrade ||
		!strings.EqualFold(res.Header.Get(httpstream.HeaderUpgrade), spdy.HeaderSpdy31) {
		return nil, errLegacyProtocol
	}
	switch res.Header.Get(httpstream.HeaderProtocolVersion) {
	case protocol.StreamProtocolV4Name, protocol.StreamProtocolV5Name:
	default:
		return nil, errLegacyProtocol
	}
	conn, err := spdy.NewClientConnectionWithPings(u.socket, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return checkedConnection{conn, &u.missing}, nil
}

type checkedConnection struct {
	httpstream.Connection
	missing *atomic.Bool
}

func (c checkedConnection) CreateStream(h http.Header) (httpstream.Stream, error) {
	s, err := c.Connection.CreateStream(h)
	if err != nil || h.Get(corev1.StreamType) != corev1.StreamTypeError {
		return s, err
	}
	return &checkedStatus{Stream: s, missing: c.missing}, nil
}

type checkedStatus struct {
	httpstream.Stream
	body    *bytes.Reader
	missing *atomic.Bool
}

func (s *checkedStatus) Read(p []byte) (int, error) {
	if s.body == nil {
		const limit = 64 << 10
		raw, err := io.ReadAll(io.LimitReader(s.Stream, limit+1))
		if err != nil || len(raw) > limit || !validCommandStatus(raw) {
			s.missing.Store(true)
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

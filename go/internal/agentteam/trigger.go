package agentteam

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// TriggerScope is the locked deployment binding, never request data.
type TriggerScope struct {
	Tenant, Project, Deployment, Activator, SecretRef string
}

var (
	deliveryID       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)
	deploymentID     = regexp.MustCompile(`^atd-[a-f0-9]{24}$`)
	secretRef        = regexp.MustCompile(`^sec-[a-z0-9-]{1,64}$`)
	signatureV1      = regexp.MustCompile(`^v1=[a-f0-9]{64}$`)
	ErrTriggerDenied = errors.New("trigger denied")
)

func (s TriggerScope) valid() bool {
	return strings.TrimSpace(s.Tenant) != "" && strings.TrimSpace(s.Project) != "" && strings.TrimSpace(s.Activator) != "" && deploymentID.MatchString(s.Deployment)
}

// CheckInvocation checks key syntax and requires a live, separate invoke
// decision. The callback also verifies the binding and activator grants.
func CheckInvocation(s TriggerScope, caller, key string, allow func(TriggerScope, string) bool) error {
	if !s.valid() || strings.TrimSpace(caller) == "" || !deliveryID.MatchString(key) || allow == nil || !allow(s, caller) {
		return ErrTriggerDenied
	}
	return nil
}

func singleHeader(h http.Header, key string) string {
	var value string
	for name, values := range h {
		if strings.EqualFold(name, key) {
			if value != "" || len(values) != 1 || values[0] == "" {
				return ""
			}
			value = values[0]
		}
	}
	return value
}

// VerifyDelivery authenticates bounded raw POST bytes before parsing.
// resolve must check the current activator grants and return a key unique
// to this tenant and deployment. The ID still needs a durable replay claim.
func VerifyDelivery(s TriggerScope, h http.Header, body []byte, now time.Time, resolve func(TriggerScope) ([]byte, bool)) (string, error) {
	if !s.valid() || !secretRef.MatchString(s.SecretRef) || resolve == nil || len(body) > 64<<10 || now.IsZero() {
		return "", ErrTriggerDenied
	}
	for name := range h {
		if strings.EqualFold(name, "Content-Encoding") {
			return "", ErrTriggerDenied
		}
	}
	stamp := singleHeader(h, "X-Kionga-Timestamp")
	id := singleHeader(h, "X-Kionga-Delivery")
	sig := singleHeader(h, "X-Kionga-Signature")
	ts, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil || ts <= 0 || strconv.FormatInt(ts, 10) != stamp || ts < now.Unix()-300 || ts > now.Unix()+300 || !deliveryID.MatchString(id) || !signatureV1.MatchString(sig) {
		return "", ErrTriggerDenied
	}
	key, ok := resolve(s)
	if !ok || len(key) == 0 {
		return "", ErrTriggerDenied
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1\n" + s.Deployment + "\n" + stamp + "\n" + id + "\n"))
	mac.Write(body)
	got, err := hex.DecodeString(sig[3:])
	if err != nil || !hmac.Equal(got, mac.Sum(nil)) {
		return "", ErrTriggerDenied
	}
	return id, nil
}

package store

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/crypto/bcrypt"
)

// LocalAccountKind stores password logins for local (non-OIDC) deployments.
// They let an administrator create real non-admin identities on a laptop or
// single VM without an identity provider. Authorization still comes only from
// the subject's UserAccess profile.
const LocalAccountKind = "local_account"

// MinLocalPasswordLength follows NIST SP 800-63B's floor for memorized
// secrets chosen by a user.
const MinLocalPasswordLength = 12

type LocalAccount struct {
	Subject      string    `json:"subject"`
	PasswordHash string    `json:"password_hash"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// dummyHash keeps VerifyLocalPassword's timing similar for unknown subjects.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("kionga-timing-equalizer"), bcrypt.DefaultCost)

var ErrWeakPassword = fmt.Errorf("password must be at least %d characters", MinLocalPasswordLength)

func validLocalSubject(subject string) bool {
	if subject == "" || len(subject) > 128 {
		return false
	}
	for _, r := range subject {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("._@-", r)) {
			return false
		}
	}
	return true
}

// SetLocalPassword creates or replaces the password for subject.
func SetLocalPassword(docs Documents, subject, password, actor string) error {
	if !validLocalSubject(subject) {
		return errors.New("subject may contain only letters, digits, '.', '_', '@' and '-'")
	}
	if len(password) < MinLocalPasswordLength {
		return ErrWeakPassword
	}
	if len(password) > 72 {
		return errors.New("password must be at most 72 bytes")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	_, err = UpdateDoc(docs, LocalAccountKind, subject, func(current LocalAccount, exists bool) (LocalAccount, error) {
		if !exists {
			current = LocalAccount{Subject: subject, CreatedAt: now}
		}
		current.PasswordHash, current.UpdatedAt = string(hash), now
		return current, nil
	}, "local_account.password_set", actor)
	return err
}

// VerifyLocalPassword reports whether password matches subject's account.
func VerifyLocalPassword(docs Documents, subject, password string) bool {
	account, err := GetDoc[LocalAccount](docs, LocalAccountKind, subject)
	if err != nil || !account.AcceptsPassword() {
		_ = bcrypt.CompareHashAndPassword(dummyHash, []byte(password))
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(password)) == nil
}

// AcceptsPassword reports whether there is a password that signs in to the
// account: its hash is one that bcrypt can verify. It takes the hash apart the
// way bcrypt.CompareHashAndPassword does. That decodes the salt, and compares
// the text of the checksum with one that it encodes itself, so only a checksum
// that is the encoding of its 23 bytes can match. Bits of the salt that decoding drops, and
// anything after the checksum, do not stop a sign-in and are not refused here.
func (a LocalAccount) AcceptsPassword() bool {
	const saltLength, checksumLength, checksumBytes = 22, 31, 23
	if _, err := bcrypt.Cost([]byte(a.PasswordHash)); err != nil {
		return false
	}
	digits := a.PasswordHash[len("$2a$10$"):]
	if a.PasswordHash[2] == '$' { // a version without a letter
		digits = a.PasswordHash[len("$2$10$"):]
	}
	if len(digits) < saltLength+checksumLength {
		return false
	}
	checksum := digits[saltLength:saltLength+checksumLength] + "="
	_, saltErr := bcryptEncoding.DecodeString(digits[:saltLength] + "==")
	decoded, err := bcryptEncoding.DecodeString(checksum)
	return saltErr == nil && err == nil && len(decoded) == checksumBytes && bcryptEncoding.EncodeToString(decoded) == checksum
}

// bcryptEncoding is the base64 variant inside a bcrypt hash, which leaves out
// the padding.
var bcryptEncoding = base64.NewEncoding("./ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")

// acceptsPassword reports whether VerifyLocalPassword can succeed for a stored
// account.
func acceptsPassword(raw json.RawMessage) bool {
	var account LocalAccount
	return json.Unmarshal(raw, &account) == nil && account.AcceptsPassword()
}

func (s *Store) DeleteLocalPassword(subject, actor string, checks ...AccessCheck) error {
	subject = CanonicalSubject(subject)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := runAccessChecks(s.storedProfiles(), checks); err != nil {
		return unavailable(err)
	}
	return unavailable(s.deleteDocument(LocalAccountKind, subject, passwordDeleted, actor))
}

// DeleteLocalPassword takes the locks of a profile change before the row of
// the account. SetLocalPassword holds that row, but never waits for them.
func (p *Postgres) DeleteLocalPassword(subject, actor string, checks ...AccessCheck) error {
	subject = CanonicalSubject(subject)
	return p.changeProfile(subject, false, checks, func(ctx context.Context, tx pgx.Tx) error {
		return p.deleteDocumentTx(ctx, tx, LocalAccountKind, subject, passwordDeleted, actor)
	})
}

const passwordDeleted = "local_account.deleted" // #nosec G101 -- an audit action

// LocalAccountExists reports whether a password login exists for subject.
func LocalAccountExists(docs Documents, subject string) bool {
	_, err := docs.GetDocument(LocalAccountKind, subject)
	return err == nil
}

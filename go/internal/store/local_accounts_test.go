package store

import (
	"strings"
	"testing"

	"golang.org/x/crypto/bcrypt"
)

// A stored hash counts as a password exactly when some password signs in with
// it. The file store and PostgreSQL both ask acceptsPassword.
func TestOnlyAVerifiableHashAcceptsAPassword(t *testing.T) {
	const password = "long-enough-password"
	raw, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	hash := string(raw)
	for name, test := range map[string]struct {
		hash string
		want bool
	}{
		"a hash":                  {hash, true},
		"none":                    {"", false},
		"one character":           {"x", false},
		"plain text":              {strings.Repeat("password", 8), false},
		"cut short":               {hash[:len(hash)-1], false},
		"more after the hash":     {hash + "\n", true},
		"an unknown version":      {"$9" + hash[2:], false},
		"an impossible cost":      {hash[:4] + "99" + hash[6:], false},
		"a character out of base": {hash[:10] + "!" + hash[11:], false},
		"an impossible checksum":  {hash[:len(hash)-1] + "B", false},
		"a padded checksum":       {hash[:58] + ".=", false},
		"a break in the checksum": {hash[:58] + "\n" + hash[59:], false},
		"a break in the salt":     {hash[:20] + "\r" + hash[21:], false},
		"a version of one digit":  {"$2$" + hash[4:], true},
		"another separator":       {hash[:40] + "$" + hash[41:], false},
	} {
		s := New()
		if _, err := UpdateDoc(s, LocalAccountKind, "ada", func(LocalAccount, bool) (LocalAccount, error) {
			return LocalAccount{Subject: "ada", PasswordHash: test.hash}, nil
		}, "test", "root"); err != nil {
			t.Fatal(err)
		}
		if got := VerifyLocalPassword(s, "ada", password); got != test.want {
			t.Errorf("%s: sign-in is %v, want %v", name, got, test.want)
		}
		s.mu.Lock()
		counted := len(s.storedProfiles().Passwords) == 1
		s.mu.Unlock()
		if counted != test.want {
			t.Errorf("%s: counted as a password is %v, want %v", name, counted, test.want)
		}
	}
	// The last character of the checksum has two bits that are always zero,
	// and that of the salt four that nobody reads. Every character is tried in
	// both places: what still signs in counts, and a checksum that bcrypt never
	// writes does not.
	const alphabet = "./ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	accepted, sameSalt := 0, 0
	for i := range alphabet {
		account := LocalAccount{PasswordHash: hash[:59] + alphabet[i:i+1]}
		if account.AcceptsPassword() != (i%4 == 0) {
			t.Errorf("a checksum that ends with %q counts: %v", alphabet[i], account.AcceptsPassword())
		}
		if account.AcceptsPassword() {
			accepted++
		}
		account.PasswordHash = hash[:28] + alphabet[i:i+1] + hash[29:]
		if bcrypt.CompareHashAndPassword([]byte(account.PasswordHash), []byte(password)) == nil {
			sameSalt++
		}
		if !account.AcceptsPassword() {
			t.Errorf("a salt that ends with %q does not count", alphabet[i])
		}
	}
	if accepted != 16 || sameSalt != 16 {
		t.Errorf("%d checksums count and %d salts sign in, want 16 of each", accepted, sameSalt)
	}
}

func TestLocalPasswords(t *testing.T) {
	s := New()
	if err := SetLocalPassword(s, "alice", "short", "admin"); err == nil {
		t.Fatal("weak password accepted")
	}
	if err := SetLocalPassword(s, "bad subject!", "long-enough-password", "admin"); err == nil {
		t.Fatal("invalid subject accepted")
	}
	if err := SetLocalPassword(s, "alice", "long-enough-password", "admin"); err != nil {
		t.Fatal(err)
	}
	if !VerifyLocalPassword(s, "alice", "long-enough-password") || VerifyLocalPassword(s, "alice", "wrong-password-xx") || VerifyLocalPassword(s, "bob", "long-enough-password") {
		t.Fatal("password verification incorrect")
	}
	raw, _ := s.GetDocument(LocalAccountKind, "alice")
	if strings.Contains(string(raw), "long-enough-password") {
		t.Fatal("plaintext password stored")
	}
	if !LocalAccountExists(s, "alice") || LocalAccountExists(s, "bob") {
		t.Fatal("existence check incorrect")
	}
}

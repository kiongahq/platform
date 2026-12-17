package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kiongahq/platform/internal/keyring"
	"github.com/kiongahq/platform/internal/keyring/keyringtest"
	"github.com/kiongahq/platform/internal/store"
)

func TestRewrapCommandDryRunThenApply(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	static, _ := keyring.NewStatic(key)
	dataPath := filepath.Join(t.TempDir(), "platform.json")
	repo := store.New(dataPath)
	sealed, _ := static.Seal(context.Background(), []byte("hf_alice"), []byte("alice"))
	if err := repo.SaveHubAccount("alice", store.HubAccount{Username: "alice", Ciphertext: string(sealed)}); err != nil {
		t.Fatal(err)
	}
	stub := keyringtest.New(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("KIONGA_DATA_PATH", dataPath)
	t.Setenv("KIONGA_CREDENTIAL_KEY", key)
	t.Setenv("KIONGA_KEY_PROVIDER", "openbao")
	t.Setenv("OPENBAO_ADDR", stub.URL())
	t.Setenv("OPENBAO_TRANSIT_KEY", "kionga-credential")
	t.Setenv("OPENBAO_AUTH_ROLE", "kionga-gateway")
	t.Setenv("OPENBAO_AUTH_JWT_FILE", keyringtest.WriteJWT(t, stub.JWT))

	before, _ := os.ReadFile(dataPath)
	var out, errOut bytes.Buffer
	dry := filepath.Join(t.TempDir(), "dry")
	if code := runRewrap([]string{"--job-dir", dry}, &out, &errOut); code != 0 {
		t.Fatalf("dry run exit %d: %s", code, errOut.String())
	}
	if after, _ := os.ReadFile(dataPath); !bytes.Equal(before, after) {
		t.Fatal("dry run changed the data file")
	}
	if !strings.Contains(out.String(), "1 to convert") {
		t.Fatalf("output: %s", out.String())
	}

	applied := filepath.Join(t.TempDir(), "apply")
	out.Reset()
	if code := runRewrap([]string{"--apply", "--job-dir", applied}, &out, &errOut); code != 0 {
		t.Fatalf("apply exit %d: %s", code, errOut.String())
	}
	account, _ := store.New(dataPath).HubAccount("alice")
	if !keyring.IsTransit([]byte(account.Ciphertext)) {
		t.Fatalf("not converted: %s", keyring.Format([]byte(account.Ciphertext)))
	}
	for _, name := range []string{"snapshot.jsonl", "applied.jsonl", "progress.log", "report.md", "before_after.csv"} {
		if _, err := os.Stat(filepath.Join(applied, name)); err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
	}
	if code := runRewrap([]string{"--restore", filepath.Join(applied, "applied.jsonl")}, &out, &errOut); code != 0 {
		t.Fatalf("restore exit %d: %s", code, errOut.String())
	}
	if account, _ := store.New(dataPath).HubAccount("alice"); account.Ciphertext != string(sealed) {
		t.Fatal("restore did not bring back the static record")
	}
}

func TestRewrapCommandFailsClosedWithoutOpenBao(t *testing.T) {
	t.Setenv("DATABASE_URL", "")
	t.Setenv("KIONGA_DATA_PATH", filepath.Join(t.TempDir(), "platform.json"))
	t.Setenv("KIONGA_KEY_PROVIDER", "openbao")
	t.Setenv("OPENBAO_ADDR", "http://127.0.0.1:1")
	t.Setenv("OPENBAO_TRANSIT_KEY", "kionga-credential")
	t.Setenv("OPENBAO_AUTH_ROLE", "kionga-gateway")
	t.Setenv("OPENBAO_AUTH_JWT_FILE", keyringtest.WriteJWT(t, "jwt"))
	var out, errOut bytes.Buffer
	if code := runRewrap(nil, &out, &errOut); code != 1 || !strings.Contains(errOut.String(), "could not be reached") {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if code := runRewrap([]string{"--bogus"}, &out, &errOut); code != 2 {
		t.Fatalf("bad flag exit %d", code)
	}
}

// rewrapEnv points the command at a file repository holding one static
// Hugging Face record and at a stub OpenBao, and returns the data path and
// the original ciphertext.
func rewrapEnv(t *testing.T) (string, string) {
	t.Helper()
	key := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
	static, _ := keyring.NewStatic(key)
	dataPath := filepath.Join(t.TempDir(), "platform.json")
	sealed, _ := static.Seal(context.Background(), []byte("hf_alice"), []byte("alice"))
	if err := store.New(dataPath).SaveHubAccount("alice", store.HubAccount{Username: "alice", Ciphertext: string(sealed)}); err != nil {
		t.Fatal(err)
	}
	stub := keyringtest.New(t)
	t.Setenv("DATABASE_URL", "")
	t.Setenv("KIONGA_DATA_PATH", dataPath)
	t.Setenv("KIONGA_CREDENTIAL_KEY", key)
	t.Setenv("KIONGA_KEY_PROVIDER", "openbao")
	t.Setenv("OPENBAO_ADDR", stub.URL())
	t.Setenv("OPENBAO_TRANSIT_KEY", "kionga-credential")
	t.Setenv("OPENBAO_AUTH_ROLE", "kionga-gateway")
	t.Setenv("OPENBAO_AUTH_JWT_FILE", keyringtest.WriteJWT(t, stub.JWT))
	return dataPath, string(sealed)
}

func TestRewrapLimitFlagsParse(t *testing.T) {
	var errOut bytes.Buffer
	cfg, err := parseRewrapFlags([]string{"--apply", "--job-dir", "/var/lib/kionga-rewrap/run", "--max-rows", "250000", "--max-bytes", "209715200"}, &errOut)
	if err != nil {
		t.Fatalf("parse: %v: %s", err, errOut.String())
	}
	want := rewrapConfig{apply: true, jobDir: "/var/lib/kionga-rewrap/run", maxRows: 250000, maxBytes: 209715200}
	if cfg != want {
		t.Fatalf("got %+v, want %+v", cfg, want)
	}
	cfg, err = parseRewrapFlags(nil, &errOut)
	if err != nil || cfg.maxRows != 0 || cfg.maxBytes != 0 {
		t.Fatalf("unset limits must stay zero so the library defaults apply: %+v %v", cfg, err)
	}
}

func TestRewrapLimitFlagsRejectZeroAndNegative(t *testing.T) {
	cases := map[string][]string{
		"zero rows":      {"--apply", "--max-rows", "0"},
		"negative rows":  {"--apply", "--max-rows", "-5"},
		"zero bytes":     {"--apply", "--max-bytes", "0"},
		"negative bytes": {"--apply", "--max-bytes=-1"},
		"not a number":   {"--apply", "--max-rows", "lots"},
		"overflow":       {"--apply", "--max-bytes", "99999999999999999999"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			dataPath, _ := rewrapEnv(t)
			before, _ := os.ReadFile(dataPath)
			var out, errOut bytes.Buffer
			job := filepath.Join(t.TempDir(), "job")
			if code := runRewrap(append(args, "--job-dir", job), &out, &errOut); code != 2 {
				t.Fatalf("exit %d, want usage error 2: %s", code, errOut.String())
			}
			if !strings.Contains(errOut.String(), "usage: gateway rewrap") {
				t.Fatalf("no usage text: %s", errOut.String())
			}
			if after, _ := os.ReadFile(dataPath); !bytes.Equal(before, after) {
				t.Fatal("a rejected command changed the data file")
			}
			if _, err := os.Stat(job); !os.IsNotExist(err) {
				t.Fatal("a rejected command created the job directory")
			}
		})
	}
	var errOut bytes.Buffer
	if _, err := parseRewrapFlags([]string{"--max-rows", "0"}, &errOut); err == nil || !strings.Contains(errOut.String(), "--max-rows must be a positive number") {
		t.Fatalf("zero not explained: %v %s", err, errOut.String())
	}
}

func TestRewrapOverLimitNamesFlagsThenRaisedLimitApplies(t *testing.T) {
	dataPath, original := rewrapEnv(t)
	before, _ := os.ReadFile(dataPath)
	var out, errOut bytes.Buffer
	refused := filepath.Join(t.TempDir(), "refused")
	if code := runRewrap([]string{"--apply", "--job-dir", refused, "--max-bytes", "10"}, &out, &errOut); code != 1 {
		t.Fatalf("exit %d, want 1: %s", code, errOut.String())
	}
	msg := errOut.String()
	for _, want := range []string{"snapshot would exceed the backfill limits", "rerun gateway rewrap --apply with --max-rows 100000 --max-bytes "} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q does not contain %q", msg, want)
		}
	}
	if strings.Contains(msg, "raised limits") {
		t.Fatalf("refusal still points at limits the command cannot raise: %s", msg)
	}
	if after, _ := os.ReadFile(dataPath); !bytes.Equal(before, after) {
		t.Fatal("refused run changed the data file")
	}
	if _, err := os.Stat(refused); !os.IsNotExist(err) {
		t.Fatal("refused run created its job directory")
	}

	applied := filepath.Join(t.TempDir(), "applied")
	errOut.Reset()
	if code := runRewrap([]string{"--apply", "--job-dir", applied, "--max-rows", "1", "--max-bytes", "1048576000"}, &out, &errOut); code != 0 {
		t.Fatalf("raised limits exit %d: %s", code, errOut.String())
	}
	account, _ := store.New(dataPath).HubAccount("alice")
	if !keyring.IsTransit([]byte(account.Ciphertext)) || account.Ciphertext == original {
		t.Fatalf("not converted: %s", keyring.Format([]byte(account.Ciphertext)))
	}
}

func TestRewrapUsageDocumentsFlagsAndContainerJobDir(t *testing.T) {
	for _, want := range []string{"--max-rows N", "--max-bytes N", "--job-dir DIR", "mounted, persistent volume", "/service rewrap", "applied.jsonl", "snapshot.jsonl", "positive whole number"} {
		if !strings.Contains(rewrapUsage, want) {
			t.Fatalf("usage text does not mention %q", want)
		}
	}
	var out, errOut bytes.Buffer
	if code := runRewrap([]string{"-h"}, &out, &errOut); code != 2 || !strings.Contains(errOut.String(), "--max-bytes N") {
		t.Fatalf("-h exit %d: %s", code, errOut.String())
	}
}

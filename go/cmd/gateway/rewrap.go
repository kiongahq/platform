package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kiongahq/platform/internal/credentialrewrap"
	"github.com/kiongahq/platform/internal/httpapi"
	"github.com/kiongahq/platform/internal/keyring"
	"github.com/kiongahq/platform/internal/store"
)

const rewrapUsage = `usage: gateway rewrap [--apply] [--job-dir DIR] [--max-rows N] [--max-bytes N]
       gateway rewrap --restore DIR/applied.jsonl

Re-encrypts stored Hugging Face and GitHub tokens with the configured key
provider (KIONGA_KEY_PROVIDER). Without --apply it only reports what would
change. With --apply it first snapshots every row it will change to the job
directory, logs progress to DIR/progress.log and ends with DIR/report.md and
DIR/before_after.csv. Reports hold ciphertext formats and counts, never
tokens.

Flags:
  --apply          write the converted ciphertext (default: dry run)
  --job-dir DIR    directory for this run's files; it must not exist yet and
                   its parent must. Default /tmp/kionga-credential-rewrap-<time>.
                   Every run writes progress.log, report.md and
                   before_after.csv; an applied run also writes snapshot.jsonl
                   (the old ciphertext of every row it changes) and
                   applied.jsonl (what --restore reads). The last two hold
                   ciphertext and are mode 0600.
  --max-rows N     with --apply, refuse when more than N rows need converting
                   (default 100000)
  --max-bytes N    with --apply, refuse when the snapshot would be larger than
                   N bytes (default 104857600, 100 MB)
  --restore FILE   put back the ciphertext an applied run replaced, from that
                   run's applied.jsonl; it reads only that file

The limits keep a run's snapshot reviewable. Raise them only after the
operator approves the larger run; N must be a positive whole number.

In a container (the gateway image is distroless, with no shell), run it as
"/service rewrap" and pass --job-dir on a mounted, persistent volume, for
example --job-dir /var/lib/kionga-rewrap/2026-11-29. The default under /tmp
is lost when the container restarts, and with it the snapshot and the
applied.jsonl that --restore needs.

Moving from static to openbao: run it with the openbao settings and
KIONGA_CREDENTIAL_KEY, so it can open the old records; remove the key from
the gateway once the report shows nothing left to convert.

With the file repository (no DATABASE_URL), stop the gateway first: the file
has one writer.
`

// rewrapConfig is the parsed command line.
type rewrapConfig struct {
	apply    bool
	jobDir   string
	restore  string
	maxRows  int
	maxBytes int64
}

// parseRewrapFlags reads the command line. Zero limits mean "use the
// protocol defaults" inside credentialrewrap, so an explicit --max-rows or
// --max-bytes must be positive: a typed 0 never silently means the default.
func parseRewrapFlags(args []string, stderr io.Writer) (rewrapConfig, error) {
	var cfg rewrapConfig
	flags := flag.NewFlagSet("rewrap", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { fmt.Fprint(stderr, rewrapUsage) }
	flags.BoolVar(&cfg.apply, "apply", false, "write the converted ciphertext (default: dry run)")
	flags.StringVar(&cfg.jobDir, "job-dir", "", "directory for the snapshot, progress log and report (default /tmp/kionga-credential-rewrap-<time>)")
	flags.StringVar(&cfg.restore, "restore", "", "put back the ciphertext an applied run replaced, from its applied.jsonl")
	flags.IntVar(&cfg.maxRows, "max-rows", 0, "with --apply, the most rows to convert (default 100000)")
	flags.Int64Var(&cfg.maxBytes, "max-bytes", 0, "with --apply, the largest snapshot in bytes (default 104857600)")
	if err := flags.Parse(args); err != nil {
		return cfg, err
	}
	if flags.NArg() > 0 {
		flags.Usage()
		return cfg, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	var bad error
	flags.Visit(func(f *flag.Flag) {
		switch {
		case bad != nil:
		case f.Name == "max-rows" && cfg.maxRows <= 0:
			bad = fmt.Errorf("--max-rows must be a positive number of rows, got %d", cfg.maxRows)
		case f.Name == "max-bytes" && cfg.maxBytes <= 0:
			bad = fmt.Errorf("--max-bytes must be a positive number of bytes, got %d", cfg.maxBytes)
		}
	})
	if bad != nil {
		fmt.Fprintf(stderr, "rewrap: %v\n", bad)
		flags.Usage()
		return cfg, bad
	}
	return cfg, nil
}

func runRewrap(args []string, stdout, stderr io.Writer) int {
	cfg, err := parseRewrapFlags(args, stderr)
	if err != nil {
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	repo, closeRepo, err := openSealedCredentialStore(ctx)
	if err != nil {
		fmt.Fprintf(stderr, "rewrap: %v\n", err)
		return 1
	}
	defer closeRepo()
	if cfg.restore != "" {
		if _, _, err := credentialrewrap.Restore(repo, cfg.restore, stdout); err != nil {
			fmt.Fprintf(stderr, "rewrap restore: %v\n", err)
			return 1
		}
		return 0
	}
	ring, err := keyring.FromEnv(ctx, os.Getenv)
	if err != nil {
		fmt.Fprintf(stderr, "rewrap: credential keyring: %v\n", err)
		return 1
	}
	dir := cfg.jobDir
	if dir == "" {
		dir = credentialrewrap.DefaultJobDir(time.Now())
	}
	result, err := credentialrewrap.Run(ctx, repo, ring, credentialrewrap.Options{
		Apply:    cfg.apply,
		JobDir:   dir,
		AAD:      httpapi.SealedCredentialAAD,
		Console:  stdout,
		MaxRows:  cfg.maxRows,
		MaxBytes: cfg.maxBytes,
	})
	if err != nil {
		fmt.Fprintf(stderr, "rewrap: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "credential rewrap: %d records, %d to convert, counts %v\n", result.Total, result.Targets, result.Counts)
	if result.Incomplete() {
		return 3
	}
	return 0
}

func openSealedCredentialStore(ctx context.Context) (store.SealedCredentialStore, func(), error) {
	if databaseURL := os.Getenv("DATABASE_URL"); databaseURL != "" {
		postgres, err := store.OpenPostgres(ctx, databaseURL, os.Getenv("KIONGA_TENANT"))
		if err != nil {
			return nil, nil, fmt.Errorf("open PostgreSQL repository: %w", err)
		}
		return postgres, postgres.Close, nil
	}
	dataPath := os.Getenv("KIONGA_DATA_PATH")
	if dataPath == "" {
		dataPath = "data/platform.json"
	}
	fileStore, err := store.Open(dataPath)
	if err != nil {
		return nil, nil, fmt.Errorf("file repository: %w", err)
	}
	return fileStore, func() {}, nil
}

// logKeyring records which provider seals credentials, never key material.
func logKeyring(ring *keyring.Ring) {
	switch {
	case ring.Provider() == keyring.ProviderOpenBao && ring.HasStatic():
		log.Printf("credential keyring: OpenBao transit seals new credentials; KIONGA_CREDENTIAL_KEY is present for records not yet rewrapped. Run 'gateway rewrap --apply', then remove it")
	case ring.Provider() == keyring.ProviderOpenBao:
		log.Printf("credential keyring: OpenBao transit; no credential key in the gateway")
	case ring.Configured():
		log.Printf("credential keyring: static KIONGA_CREDENTIAL_KEY")
	default:
		log.Printf("credential keyring: not configured; account connections are disabled until KIONGA_CREDENTIAL_KEY or KIONGA_KEY_PROVIDER=openbao is set")
	}
}

package redact

import (
	"math/rand/v2"
	"strings"
	"testing"
)

func TestShownSaysThatMoreIsHidden(t *testing.T) {
	for text, want := range map[string]string{
		`COOKIE=abc&&deploy production`:                  `COOKIE=[REDACTED] [more is hidden here] production`,
		`cookie=id=abc; session+id=private`:              `cookie=[REDACTED] [more is hidden here]`,
		`TOKEN=abc||deployProduction()`:                  `TOKEN=[REDACTED] [more is hidden here]`,
		`TOKEN='first'private deploy`:                    `TOKEN=[REDACTED] deploy`,
		`TOKEN='first'"sec ond"third deploy`:             `TOKEN=[REDACTED] [more is hidden here] deploy`,
		`TOKEN=first'second' deploy`:                     `TOKEN=[REDACTED] deploy`,
		`TOKEN=first\ second deploy`:                     `TOKEN=[REDACTED] [more is hidden here] deploy`,
		`TOKEN='a b' deploy`:                             `TOKEN=[REDACTED] deploy`,
		`TOKEN='a\' && deploy 'production'`:              `TOKEN=[REDACTED] [more is hidden here]`,
		"TOKEN=\"`deploy`\" next":                        `TOKEN=[REDACTED] [more is hidden here] next`,
		`TOKEN="$(deploy)" next`:                         `TOKEN=[REDACTED] [more is hidden here] next`,
		`TOKEN=a; deploy`:                                `TOKEN=[REDACTED]; deploy`,
		`COOKIE=a; PATH=/tmp/evil deploy`:                `COOKIE=[REDACTED] [more is hidden here] deploy`,
		`curl -H 'Authorization: Basic abc' https://x`:   `curl -H 'Authorization: [REDACTED]' https://x`,
		`echo authorization: abc deploy`:                 `echo authorization: [REDACTED] [more is hidden here]`,
		`git clone https://me:a;deploy@example.com next`: `git clone https://[REDACTED] [more is hidden here]@example.com next`,
		`bash -c "TOKEN='a'"; deploy`:                    `bash -c "TOKEN=[REDACTED]"; deploy`,
		`{"password":"a b","next":"c"}`:                  `{"password":[REDACTED],"next":"c"}`,
	} {
		got := Shown(text)
		if got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
		if again := Shown(got); again != got {
			t.Errorf("%q: a second pass made %q", text, again)
		}
		if plain := With(text, nil); plain != strings.ReplaceAll(want, hiddenMore, Mask) {
			t.Errorf("%q became %q without the notes", text, plain)
		}
	}
	if got := arguments("node", "-e", "TOKEN=abc||deployProduction()")[2]; got != "TOKEN="+hiddenRest {
		t.Errorf("the program became %q", got)
	}
}

// Shell words are put together from parts, so what belongs to the secret and
// what is another command is known here. "s" stands for the secret only.
func TestShellCommandsShowNoSecretAndHideNothingSilently(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	pick := func(from ...string) string { return from[random.IntN(len(from))] }
	unmasked := strings.NewReplacer(hiddenMore, "", Mask, "", "password", "")
	for _, around := range []struct {
		before, after string
		parts         []string
	}{
		{"", "", []string{"sss", `s\ s`, `s\;s`, `s\&s`, `\'s`, `\"s`, "s,s", `'sss'`, `'s s'`, `'s;s'`, `'s,s'`, `'s"s'`, `'s\s'`, `"sss"`, `"s s"`, `"s; s"`, `"s's"`, `"s\"s"`, `"s&&s"`, `"s\\"`}},
		{`bash -c "`, `"`, []string{"sss", "s,s", `'sss'`, `'s s'`, `'s;s'`, `'s&&s'`, `\"s s\"`, `\"s;s\"`}},
		{`bash -c '`, `'`, []string{"sss", "s,s", `"sss"`, `"s s"`, `"s;s"`, `"s&&s"`}},
	} {
		for range 15_000 {
			var command strings.Builder
			command.WriteString(around.before + pick("", "X=1 ", "cd /x && ") + pick("TOKEN=", "DB_PASSWORD=", "COOKIE=", "--api-key ", "--password="))
			for range 1 + random.IntN(4) {
				command.WriteString(pick(around.parts...))
			}
			command.WriteString(pick(" ", "; ", "&&", " && ", "||", " | ", "|", "&", "\n") + pick("deploy", "Y=2 deploy") + around.after + pick("", "; ", " x"))
			got := Shown(command.String())
			if strings.Contains(strings.ReplaceAll(unmasked.Replace(got), "bash", ""), "s") {
				t.Fatalf("%q shows a part of the secret: %q", command.String(), got)
			}
			if !strings.Contains(got, "deploy") && !strings.Contains(got, hiddenMore) {
				t.Fatalf("%q hides a command without saying so: %q", command.String(), got)
			}
			if again := Shown(got); again != got {
				t.Fatalf("%q became %q, and a second pass made %q", command.String(), got, again)
			}
		}
	}
}

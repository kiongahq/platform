package redact

import (
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestShownSaysThatMoreIsHidden(t *testing.T) {
	const more = "[REDACTED] [more is hidden here]"
	for text, want := range map[string]string{
		`TOKEN='first'private deploy`:                   `TOKEN=[REDACTED] deploy`,
		`TOKEN='first'"sec ond"third deploy`:            `TOKEN=[REDACTED] deploy`,
		`TOKEN=first'second' deploy`:                    `TOKEN=[REDACTED] deploy`,
		`TOKEN='a b' deploy`:                            `TOKEN=[REDACTED] deploy`,
		`TOKEN=a; deploy`:                               `TOKEN=[REDACTED]; deploy`,
		`TOKEN=a,b deploy`:                              `TOKEN=[REDACTED] deploy`,
		`TOKEN='a';deploy`:                              `TOKEN=[REDACTED];deploy`,
		`echo "it's"; TOKEN=abc' private' deploy`:       `echo "it's"; TOKEN=[REDACTED] deploy`,
		`echo 'say "hi'; TOKEN="a b" deploy`:            `echo 'say "hi'; TOKEN=[REDACTED] deploy`,
		`curl -H 'Authorization: Basic abc' https://x`:  `curl -H 'Authorization: [REDACTED]' https://x`,
		`curl -d "{\"password\":\"x y\"}" https://x`:    `curl -d "{\"password\":[REDACTED]}" https://x`,
		`curl -d '{"password":"x","amount":5}' x`:       `curl -d '{"password":[REDACTED],"amount":5}' x`,
		`bash -c "TOKEN='a'"; deploy`:                   `bash -c "TOKEN=[REDACTED]"; deploy`,
		`bash -c "TOKEN=a deploy" next`:                 `bash -c "TOKEN=[REDACTED] deploy" next`,
		"echo `date`; TOKEN=a deploy":                   "echo `date`; TOKEN=[REDACTED] deploy",
		`echo $(date '+%d'); (TOKEN=a deploy)`:          `echo $(date '+%d'); (TOKEN=[REDACTED] deploy)`,
		`echo $'it\'s'; TOKEN=a' b' deploy`:             `echo $'it\'s'; TOKEN=[REDACTED] [more is hidden here]`,
		`{"password":"a b","next":"c"}`:                 `{"password":[REDACTED],"next":"c"}`,
		`{"password":123456,"next":"c"}`:                `{"password":[REDACTED],"next":"c"}`,
		`{"max_tokens":77,"use_token":true}`:            `{"max_tokens":77,"use_token":true}`,
		"# it is a test\nTOKEN=a deploy":                "# it is a test\nTOKEN=[REDACTED] deploy",
		"Cookie: abc\nHost: example.com":                "Cookie: [REDACTED]\nHost: example.com",
		"the token was removed, deploy --use-token now": "the token was removed, deploy --use-token now",

		`TOKEN='first',private deploy`:          `TOKEN=[REDACTED] deploy`,
		`echo TOKEN='a', next`:                  `echo TOKEN=[REDACTED] next`,
		`TOKEN=first,`:                          `TOKEN=[REDACTED]`,
		`TOKEN=first,; deploy`:                  `TOKEN=[REDACTED]; deploy`,
		`["TOKEN=a", "deploy"]`:                 `["TOKEN=[REDACTED]", "deploy"]`,
		`echo "use --api-key" deploy`:           `echo "use --api-key" deploy`,
		`"--use-token" deploy`:                  `"--use-token" deploy`,
		`x "--password" --region eu`:            `x "--password" --region eu`,
		`x --region 2> /dev/null eu`:            `x --region 2> /dev/null eu`,
		`x --use-token 2> /dev/null deploy`:     `x --use-token 2> /dev/null deploy`,
		`x --no-password > log deploy`:          `x --no-password > log deploy`,
		`x --api-key a 2> /dev/null deploy`:     `x --api-key [REDACTED] 2> /dev/null deploy`,
		`curl -H "Cookie: Basic abc" https://x`: `curl -H "Cookie: [REDACTED]" https://x`,

		// Something else is hidden too, and the end of it is known.
		`COOKIE=Basic deploy`:                 "COOKIE=" + more,
		`TOKEN='first'}private deploy`:        "TOKEN=" + more + " deploy",
		`COOKIE=abc&&deploy production`:       "COOKIE=" + more,
		`cookie=id=abc; session+id=private`:   "cookie=" + more,
		`cookie=session=private; o=private2`:  "cookie=" + more,
		`TOKEN=a&&deploy production`:          "TOKEN=" + more + " production",
		`TOKEN=a,amount=500 deploy`:           "TOKEN=" + more + " deploy",
		`TOKEN='a;deploy' next`:               "TOKEN=" + more + " next",
		`export "TOKEN=a b" next`:             `export "TOKEN=` + more + `" next`,
		`TOKEN= deploy`:                       "TOKEN= " + more,
		`TOKEN= deploy production`:            "TOKEN= " + more,
		"TOKEN=\ndeploy production":           "TOKEN=\n" + more,
		"password: a b\nhost: x":              "password: " + more + "\nhost: x",
		`echo authorization: abc deploy`:      "echo authorization: " + more,
		`docker run --env "TOKEN=a b"c next`:  `docker run --env "TOKEN=` + more,
		`x?token=a&page=2 next`:               `x?token=` + more + ` next`,
		`TOKEN=a;COOKIE=b; c=private`:         "TOKEN=" + more,
		`TOKEN=a&&--api-key 'private' deploy`: "TOKEN=" + more + " [REDACTED] deploy",
		`psql "host=x password=a;b" next`:     `psql "host=x password=` + more + `" next`,
		`cookie: a; Path=/` + "\nHost: x.org": "cookie: " + more + "\nHost: x.org",

		// The value is not the next word, or its option has quotes.
		`set -- --api-key 2> /dev/null private`:   "set -- --api-key " + more,
		`set -- --api-key 2>/dev/null private`:    "set -- --api-key " + more,
		`set -- --api-key > /dev/null private`:    "set -- --api-key " + more,
		`set -- --api-key &> /dev/null private`:   "set -- --api-key " + more,
		`set -- --api-key {fd}</dev/null private`: "set -- --api-key " + more,
		`set -- --api-key>/dev/null private`:      "set -- --api-key>" + more,
		`set -- "--api-key" private`:              `set -- "--api-key" ` + more,
		`set -- '--api-key' 'private' deploy`:     `set -- '--api-key' ` + more,
		`set -- --"api-key" private`:              `set -- --"api-key" ` + more,
		`set -- --api-key"" private`:              `set -- --api-key"" ` + more,
		`bash -c "x \"--api-key\" private"`:       `bash -c "x \"--api-key\" ` + more,
		`run(["x", "--api-key", "private"])`:      `run(["x", "--api-key", ` + more,
		`x --region "--api-key" private`:          `x --region "--api-key" ` + more,
		`TOKEN='first'} deploy`:                   "TOKEN=" + more + " deploy",
		`set -- $'--api-key' private`:             `set -- $'--api-key' ` + more,
		`set -- $"--api-key" private`:             `set -- $"--api-key" ` + more,
		`set -- --$'api-key' private`:             `set -- --$'api-key' ` + more,
		`set -- "--api-key" "--region private"`:   `set -- "--api-key" ` + more,
		`set -- "--api-key" ,private`:             `set -- "--api-key" ` + more,
		`set -- "--api-key" --region" private"`:   `set -- "--api-key" ` + more,
		`run(["x", "--api-key" , "private"])`:     `run(["x", "--api-key" ` + more,

		// The value looks like another option, or starts with a sign.
		`set -- --api-key "--region private" deploy`:    `set -- --api-key [REDACTED] [more is hidden here] deploy`,
		`set -- --api-key '--region private' deploy`:    `set -- --api-key [REDACTED] [more is hidden here] deploy`,
		`set -- --api-key "--region"" private" deploy`:  `set -- --api-key [REDACTED] [more is hidden here] deploy`,
		`set -- --api-key --region" private" deploy`:    `set -- --api-key [REDACTED] [more is hidden here] deploy`,
		`set -- --api-key $'--region private' deploy`:   `set -- --api-key ` + more,
		`set -- --api-key \"--region private\" deploy`:  `set -- --api-key ` + more,
		`set -- --api-key \"--region\" deploy`:          `set -- --api-key ` + more,
		`(x "--api-key" --region)`:                      `(x "--api-key" --region)`,
		`((x "--api-key" --region)); deploy`:            `((x "--api-key" --region)); deploy`,
		`y=$(x "--api-key" --region) z`:                 `y=$(x "--api-key" --region) z`,
		`(x --api-key "--region) private")`:             `(x --api-key ` + more + ")",
		`f(--api-key --region)private`:                  `f(--api-key ` + more,
		`set -- --api-key "--region" eu`:                `set -- --api-key "--region" eu`,
		`set -- --api-key =private deploy`:              `set -- --api-key ` + more,
		`set -- --api-key :private`:                     `set -- --api-key [REDACTED]`,
		`set -- --api-key = private deploy`:             `set -- --api-key ` + more,
		`set -- --api-key =`:                            `set -- --api-key [REDACTED]`,
		`set -- --api-key : private deploy`:             `set -- --api-key ` + more,
		`set -- --max-tokens = 77 deploy`:               `set -- --max-tokens = 77 deploy`,
		`run(["x", "--api-key", "--region,"])`:          `run(["x", "--api-key", ` + more,
		`run(["x", "--api-key", "--region", "eu"])`:     `run(["x", "--api-key", "--region", "eu"])`,
		`bash -c "x --api-key \"--region\", next"`:      `bash -c "x --api-key [REDACTED] [more is hidden here] next"`,
		`set -- --api-key --region="$(printf private)"`: `set -- --api-key ` + more,
		`set -- --max-tokens =77 deploy`:                `set -- --max-tokens =77 deploy`,
		"set -- --api-key =\nprivate":                   "set -- --api-key " + more,
		`set -- --api-key --region"";deploy`:            `set -- --api-key --region"";deploy`,
		`set -- --api-key --region""|deploy`:            `set -- --api-key --region""|deploy`,
		`set -- --api-key --region=(private`:            `set -- --api-key ` + more,
		"set -- --api-key --region=`private":            "set -- --api-key " + more,

		// A shell takes a carriage return for a part of the word, unless it ends a line.
		"set -- --api-key alpha\rbeta deploy":         "set -- --api-key [REDACTED] deploy",
		"set -- --api-key --region\rprivate deploy":   "set -- --api-key [REDACTED] [more is hidden here] deploy",
		"docker run --env 'TOKEN=a'\rprivate next":    "docker run --env 'TOKEN=" + more,
		"TOKEN=a\fprivate\vprivate deploy":            "TOKEN=[REDACTED] deploy",
		"git clone https://me:first\rprivate@x.org a": "git clone https://[REDACTED]@x.org a",
		"x --region eu\rdeploy":                       "x --region eu\u240ddeploy",
		"x --region eu\fnext\vdeploy":                 "x --region eu\u240cnext\u240bdeploy",
		"Cookie: abc\r\nHost: example.com":            "Cookie: [REDACTED]\r\nHost: example.com",
		"x --region eu\r\nTOKEN=a deploy\r\nnext\r\n": "x --region eu\r\nTOKEN=[REDACTED] deploy\r\nnext\r\n",

		// A quote that opens at the end of a line.
		"x \"\\\n--api-key\" private next":   "x \"\\\n--api-key\" " + more,
		"x \"\\\r\n--api-key\" private next": "x \"\\\r\n--api-key\" " + more,
		"x \"\\\n--api-key\"":                "x \"\\\n--api-key\"",
		"x \"\\\n--region\" eu next":         "x \"\\\n--region\" eu next",

		// A name that a line break is in, or in front of, or behind.
		"x \"\\\n\\\n--api-key\" private next":    "x \"\\\n\\\n--api-key\" " + more,
		"x \"\\\n--cookie\" private next":         "x \"\\\n--cookie\" " + more,
		"x \"\\\n--use-token\" --region eu":       "x \"\\\n--use-token\" --region eu",
		"x \"\\\n--api-key\" --region eu":         "x \"\\\n--api-key\" --region eu",
		"x --api-key private \\\n  next --a\\\nb": "x --api-key [REDACTED] \\\n  next --a\\\nb",
		"x --api\\\n-key private next":            "x --api\\\n-key " + more,
		"x --api\\\r\n-key private next":          "x --api\\\r\n-key " + more,
		"x --api\\\n\"-key\" private next":        "x --api\\\n\"-key\" " + more,
		"x --api\\\n-key --region eu":             "x --api\\\n-key --region eu",
		"TOK\\\nEN=private next":                  "TOK\\\nEN=" + more,
		// Double quotes take the first line break out, and the shell in them the second.
		"bash -c \"x --api\\\\\\\n\n-key private\" next":     "bash -c \"x --api\\\\\\\n\n-key " + more,
		"bash -c \"x --api\\\\\\\r\n\r\n-key private\" next": "bash -c \"x --api\\\\\\\r\n\r\n-key " + more,
		"bash -c \"x --api\\\\\\\n\\\n\n-key private\" next": "bash -c \"x --api\\\\\\\n\\\n\n-key " + more,
		"bash -c \"x --api-key\\\\\\\n\n=private y\"":        "bash -c \"x --api-key\\\\\\\n\n" + more,
		"x --api\\\\\\\\\n\\\n-key 7 eu":                     "x --api\\\\\\\\\n\\\n-key 7 eu",
		"bash -c \"x --api\\\\\n-key private\" next":         "bash -c \"x --api\\\\\n-key " + more,
		"x --use-token\\\n --region eu":                      "x --use-token\\\n --region eu",
		"x --use-token\\\n=private next":                     "x --use-token\\\n" + more,
		"x --use-token\\\n\"=private\" next":                 "x --use-token\\\n" + more,
		"x --use-token\\\n'='private next":                   "x --use-token\\\n" + more,
		"x --use-token\\\n\\=private next":                   "x --use-token\\\n" + more,
		"x --use-token\\\n-id private next":                  "x --use-token\\\n" + more,
		"x --use-token\\\n\\\n=private next":                 "x --use-token\\\n" + more,
		"x \"--use-token\\\n\" --region eu":                  "x \"--use-token\\\n\" --region eu",
		"x \"--use-token\\\n\"":                              "x \"--use-token\\\n\"",
		"x \"--use-token\\\n\"=private next":                 "x \"--use-token\\\n" + more,
		"x \"--use-token\\\n\"; echo public":                 "x \"--use-token\\\n\"; echo public",
		"x --use-token\\\n; echo public":                     "x --use-token\\\n; echo public",
		"x --use-token\\\n&& echo public":                    "x --use-token\\\n&& echo public",
		"x \"--api-key\\\n\" private next":                   "x \"--api-key\\\n" + more,

		// Behind two backslashes a line ends, but quotes and backticks can take one out.
		"echo token\\\\\necho public":                     "echo token\\\\\necho public",
		"echo token\\\\\necho token\\\\\necho public":     "echo token\\\\\necho token\\\\\necho public",
		"x \\\n  --a; echo token\\\\\necho public":        "x \\\n  --a; echo token\\\\\necho public",
		"bash -c 'echo token\\\\\necho public'":           "bash -c 'echo token\\\\\necho public'",
		"echo token\\\\\\\nprivate next":                  "echo token\\\\\\\n" + more,
		"bash -c 'bash -c \"x --api\\\\\n-key private\"'": "bash -c 'bash -c \"x --api\\\\\n-key " + more,
		"bash -c $'x --api\\\\\n-key private'":            "bash -c $'x --api\\\\\n-key " + more,
		"echo token\\\\\necho public; echo `D`":           "echo token\\\\\necho public; echo `D`",
		"echo `D`; echo token\\\\\necho public":           "echo `D`; echo token\\\\\necho public",
		"echo '`' `x --api\\\\\n-key private`":            "echo '`' `x --api\\\\\n-key " + more,
		"echo \\` `x --api\\\\\n-key private`":            "echo \\` `x --api\\\\\n-key " + more,
		"echo `x --api\\\\\n-key private`":                "echo `x --api\\\\\n-key " + more,
		"x --use\\\n-token deploy next":                   "x --use\\\n-token " + more,
		"x \\\n--token private next":                      "x \\\n--token " + more,
		"x --reg\\\nion eu --api-key private next":        "x --reg\\\nion eu --api-key " + more,
		"x --api\\\n-key":                                 "x --api\\\n-key",

		// The quotes in the text of a command are its syntax, and a word can go on behind it.
		`bash -c "set -- --api-key \"--region\" deploy"`:         `bash -c "set -- --api-key \"--region\" deploy"`,
		`bash -c "set -- \"--api-key\" \"--region\" deploy"`:     `bash -c "set -- \"--api-key\" \"--region\" deploy"`,
		`bash -c "bash -c \"x --api-key \\\"--region\\\" y\""`:   `bash -c "bash -c \"x --api-key \\\"--region\\\" y\""`,
		`bash -c "set -- --api-key \"--region private\" deploy"`: `bash -c "set -- --api-key [REDACTED] [more is hidden here] deploy"`,
		`bash -c 'set -- --api-key \"--region\" deploy'`:         `bash -c 'set -- --api-key ` + more,
		`bash -c "set -- --api-key --reg"ion\ private`:           `bash -c "set -- --api-key ` + more,
		`bash -c "set -- --api-key "private`:                     `bash -c "set -- --api-key ` + more,
		`bash -c "x --api-key '--region=a;b'"\ private`:          `bash -c "x --api-key ` + more,
		`bash -c "x --api-key '--region=a;b'" next`:              `bash -c "x --api-key '--region=a;b'" next`,
		`bash -c "set -- --api-key --region" next`:               `bash -c "set -- --api-key --region" next`,
		`bash -c "bash -c 'set -- --api-key --region'"\ private`: `bash -c "bash -c 'set -- --api-key ` + more,
		`bash -xc 'set -- --api-key private':`:                   `bash -xc 'set -- --api-key ` + more,
		`bash -xc 'set -- --api-key private',`:                   `bash -xc 'set -- --api-key ` + more,
		`bash -xc 'set -- --api-key private'] next`:              `bash -xc 'set -- --api-key ` + more,
		`bash -xc 'set -- --api-key private'}`:                   `bash -xc 'set -- --api-key ` + more,
		// A value goes on behind something that was masked before.
		`set -- --api-key [REDACTED]@private deploy`:    `set -- --api-key [REDACTED] deploy`,
		`set -- --api-key [REDACTED],private deploy`:    `set -- --api-key [REDACTED] deploy`,
		`bash -c "TOKEN=[REDACTED]private deploy" next`: `bash -c "TOKEN=[REDACTED] deploy" next`,
		`x "TOKEN=[REDACTED];private" deploy`:           `x "TOKEN=` + more + `" deploy`,
		// What looks like a redirection can be a part of the word.
		`set -- --api-key [REDACTED]<(true)private deploy`:           `set -- --api-key ` + more,
		`set -- --api-key "abc"<(true)private deploy`:                `set -- --api-key ` + more,
		`set -- --api-key "abc">(true)private deploy`:                `set -- --api-key ` + more,
		`set -- --api-key abc<(true)private deploy`:                  `set -- --api-key ` + more,
		`set -- --api-key "abc"<1-9>private deploy`:                  `set -- --api-key ` + more,
		`set -- --api-key "--region"<(true)private deploy`:           `set -- --api-key ` + more,
		`set -- --api-key --region<(true)private deploy`:             `set -- --api-key ` + more,
		`bash -c 'set -- --api-key "abc"<(true)private' next`:        `bash -c 'set -- --api-key ` + more,
		`set -- "TOKEN=abc"<(true)private deploy`:                    `set -- "TOKEN=` + more,
		`TOKEN="abc"<(true)private deploy`:                           `TOKEN=` + more,
		`set -- --api-key "abc" <(true) deploy`:                      `set -- --api-key [REDACTED] <(true) deploy`,
		"set -- --api-key \"abc\"<\\\n(true)private deploy":          "set -- --api-key " + more,
		"set -- --api-key \"abc\"<\\\r\n(true)private deploy":        "set -- --api-key " + more,
		"set -- --api-key \"abc\"<1\\\n-9>private deploy":            "set -- --api-key " + more,
		"bash -c \"x --api-key 'abc'<\\\n(true)private\" next":       "bash -c \"x --api-key " + more,
		"echo `set -- --api-key \"abc\"<\\\\\n(true)private deploy`": "echo `set -- --api-key " + more,
		"set -- --api-key \"abc\"<1\\\\\n-9>private deploy":          "set -- --api-key " + more,
		// What can be an option or a password is hidden, with a note.
		`x --api-key --http2; y`:            `x --api-key ` + more + `; y`,
		`x --api-key --noEmit y`:            `x --api-key ` + more + ` y`,
		`x --api-key --private123 y`:        `x --api-key ` + more + ` y`,
		`x --api-key -p8080 y`:              `x --api-key ` + more + ` y`,
		`x --api-key "--max_tokens" 7`:      `x --api-key ` + more + ` 7`,
		`bash -c 'x --api-key --http2 y' z`: `bash -c 'x --api-key ` + more + ` y' z`,
		`x --api-key --http2=$X y`:          `x --api-key ` + more + ` y`,
		`x --api-key '--http2 b' y`:         `x --api-key [REDACTED] [more is hidden here] y`,
		`x --api-key -I/usr/include -Wall`:  `x --api-key ` + more + ` -Wall`,
		// Other ways to set a name.
		`TOKEN+=private deploy`:                                   `TOKEN+=[REDACTED] deploy`,
		`TOKEN+= deploy`:                                          `TOKEN+= ` + more,
		`TOKEN[0]=private deploy`:                                 `TOKEN[0]=[REDACTED] deploy`,
		`TOKEN[a]+="a b" deploy`:                                  `TOKEN[a]+=[REDACTED] deploy`,
		"a=(0); TOKEN[a[0]+1]=private":                            "a=(0); TOKEN" + more,
		"TOKEN[$(x --api-key private)]=public":                    "TOKEN" + more,
		"TOKEN[`x --api-key private`]=public":                     "TOKEN" + more,
		`TOKEN["]"]=private`:                                      `TOKEN` + more,
		`TOKEN[0][$(x)]=private`:                                  `TOKEN[0]` + more,
		"TOKEN[0]\\\n=private deploy":                             "TOKEN[0]\\\n=" + more,
		"TOKEN[REDACTED]=private deploy":                          "TOKEN[REDACTED]=[REDACTED] deploy",
		"TOKEN[REDACTED]+\\\n=private x":                          "TOKEN[REDACTED]+\\\n=" + more,
		"TOKEN[$(x --api-key private)][REDACTED]=1":               "TOKEN" + more,
		"TOKEN[0][REDACTED][$(x)]=private":                        "TOKEN[0][REDACTED]" + more,
		"test token[REDACTED] == production":                      "test token[REDACTED] =" + more,
		"TOKEN[REDACTED][$(x)]=private":                           "TOKEN[REDACTED]" + more,
		"TOKEN[REDACTED][0]=private deploy":                       "TOKEN[REDACTED][0]=[REDACTED] deploy",
		"TOKEN+\\\n=private deploy":                               "TOKEN+\\\n=" + more,
		"bash -c 'TOKEN[\"1\"]\\\n=private' x":                    "bash -c 'TOKEN[\"1\"]\\\n=" + more,
		"TOKEN=private \\\n  deploy":                              "TOKEN=[REDACTED] \\\n  deploy",
		"TOK\\\nEN[$(x y)]=private":                               "TOK\\\nEN" + more,
		`TOKEN["$i"]=private deploy`:                              `TOKEN["$i"]=[REDACTED] deploy`,
		`echo ${TOKENS[$(x y)]} next`:                             `echo ${TOKENS[$(x y)]} next`,
		`(( token[0]==0 )) && echo m`:                             `(( token[0]=` + more + ` )) && echo m`,
		`echo "${token[$((0))]}"; flags[0]=verbose`:               `echo "${token[$((0))]}"; flags[0]=verbose`,
		`echo ${TOKENS[@]} ${#TOKEN} ${TOKEN%%.*} next`:           `echo ${TOKENS[@]} ${#TOKEN} ${TOKEN%%.*} next`,
		`x ${TOKEN-private} next`:                                 `x ${TOKEN` + more,
		`(( token=1,count++ )); x`:                                `(( token=` + more + ` )); x`,
		`(( token="1",count++ )); x`:                              `(( token=` + more + ` )); x`,
		`let token=1,count++; x`:                                  `let token=` + more + `; x`,
		`(( token=1 )); x`:                                        `(( token=[REDACTED] )); x`,
		`TOKEN=1,count++ x`:                                       `TOKEN=[REDACTED] x`,
		`printf %s "${TOKENS[@]// /}" ${TOKEN/#a} ${TOKEN//b}; x`: `printf %s "${TOKENS[@]// /}" ${TOKEN/#a} ${TOKEN//b}; x`,
		`x ${TOKEN/a}b/private}`:                                  `x ${TOKEN/a}b/private}`,
		`x ${TOKEN/$X/private}`:                                   `x ${TOKEN` + more,
		`[[ token==0 ]]; x`:                                       `[[ token=` + more + ` ]]; x`,
		`TOKEN=a-b x; (( n++ ))`:                                  `TOKEN=[REDACTED] x; (( n++ ))`,
		`printf -v API_KEY %s private; x`:                         `printf -v API_KEY ` + more,
		`printf -v 'API_KEY[0]' %s private`:                       `printf -v 'API_KEY[0]' ` + more,
		"printf -v API_KEY \\\n %s private":                       "printf -v API_KEY " + more,
		`set -gx TOKEN private`:                                   `set -gx TOKEN ` + more,
		`set max_tokens 77; x`:                                    `set max_tokens 77; x`,
		`set TOKEN private token x`:                               `set TOKEN ` + more,
		`setenv TOKEN private`:                                    `setenv TOKEN ` + more,
		`gh secret set TOKEN --body private`:                      `gh secret set TOKEN ` + more,
		`git config --global x.token private`:                     `git config --global x.token ` + more,
		`read -r user TOKEN <<< "me private"`:                     `read -r user TOKEN <<` + more,
		"read TOKEN <<EOF\nprivate\nEOF":                          "read TOKEN <<" + more,
		`read -r TOKEN; x "$TOKEN" && set -e; y`:                  `read -r TOKEN; x "$TOKEN" && set -e; y`,
		`read -r TOKEN < file; x`:                                 `read -r TOKEN < file; x`,
		`printf '%s\n' "the token" done`:                          `printf '%s\n' "the token" done`,
		`[[ API_KEY=1,count++ -eq 0 ]]; x`:                        `[[ API_KEY=` + more + ` -eq 0 ]]; x`,
		`x "${TOKEN:0:4}" ${TOKEN: -4} ${TOKEN[0]:2}; y`:          `x "${TOKEN:0:4}" ${TOKEN: -4} ${TOKEN[0]:2}; y`,
		`x ${TOKEN:0a}; y`:                                        `x ${TOKEN` + more,
		"set -x \\\n TOKEN private":                               "set -x \\\n TOKEN " + more,
		`set -x TOKEN && y`:                                       `set -x TOKEN && y`,
		`TOKEN==private deploy`:                                   `TOKEN=` + more + ` deploy`,
		`x ${!TOKEN:0:4} y`:                                       `x ${!TOKEN:0:4} y`,
		`for API_KEY in private; do x; done`:                      `for API_KEY in ` + more,
		"for API_KEY in a \\\n private\ndo x; done":               "for API_KEY in " + more,
		`select token[0] in "a;b" private; do x; done`:            `select token[0] in ` + more,
		`python -c 'for token in items: x(token)'`:                `python -c 'for token in items: x(token)'`,
		`for max_tokens in 5 6; do x; done`:                       `for max_tokens in 5 6; do x; done`,
		`<<< private read -r API_KEY; x`:                          `<<` + more,
		`read -r -d "|" API_KEY <<< "private|"; x`:                `read -r -d "|" API_KEY <<` + more,
		`set -x "a;b" TOKEN private`:                              `set -x "a;b" TOKEN ` + more,
		`bash -c "set -x TOKEN private"`:                          `bash -c "set -x TOKEN ` + more,
		`printf "%s\n" "set API_KEY before running"; echo done`:   `printf "%s\n" "set API_KEY before running"; echo done`,
		`cat <<EOF; read -r name`:                                 `cat <<EOF; read -r name`,
		`set max_tokens 77-private; x`:                            `set max_tokens ` + more,
		`read -r cookie_banner <<< hello; x`:                      `read -r cookie_banner <<< hello; x`,
		`read -r -d \| API_KEY <<< "private|"; x`:                 `read -r -d \| API_KEY <<` + more,
		`<<< private read -aAPI_KEY; x`:                           `<<` + more,
		`while IFS= read -r a TOKEN; do x; done <<< private`:      `while IFS= read -r a TOKEN; do x; done <<` + more,
		"cat > a.md <<EOF\nPlease read the token first.\nEOF":     "cat > a.md <<EOF\nPlease read the token first.\nEOF",
		"for API_KEY # comment\nin private; do x; done":           "for API_KEY # comment\nin " + more,
		`set -x \; TOKEN private`:                                 `set -x \; TOKEN ` + more,
		`echo set API_KEY before running; echo done`:              `echo set API_KEY before running; echo done`,
		`echo set TOKEN a; set -x TOKEN private`:                  `echo set TOKEN a; set -x TOKEN ` + more,
		`while read -r TOKEN; do x; done <<< private`:             `while read -r TOKEN; do x; done <<` + more,
		`2>/dev/null read API_KEY <<< private; x`:                 `2>/dev/null read API_KEY <<` + more,
		`IFS=" " read API_KEY <<< private; x`:                     `IFS=" " read API_KEY <<` + more,
		`printf -v API_KEY</dev/null %s private; x`:               `printf -v API_KEY` + more,
		`printf -v 2>/dev/null API_KEY %s private; x`:             `printf -v 2>/dev/null API_KEY ` + more,
		`printf -vAPI_KEY private; x`:                             `printf -vAPI_KEY ` + more,
		`read cookie_banner API_KEY <<< "banner private"; x`:      `read cookie_banner API_KEY <<` + more,
		`git config --file cookies_dir x.token private`:           `git config --file cookies_dir x.token ` + more,
		`git -C a config x.token private`:                         `git -C a config x.token ` + more,
		"echo \u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a; set API_KEY private": "echo \u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a\u212a; set API_KEY " + more,
		`read -r line <<< hello; echo "API_KEY is required"`:                                     `read -r line <<< hello; echo "API_KEY is required"`,
		`read -r line <<< "the token is needed"; x`:                                              `read -r line <<< "the token is needed"; x`,
		`read -r -p "Enter token: " line <<< hello; x`:                                           `read -r -p "Enter token: " line <<< hello; x`,
		`printf "%s\n" -v TOKEN before`:                                                          `printf "%s\n" -v TOKEN before`,
		`set API_KEY; x`:                                                                         `set API_KEY; x`,
		`read Co"okie" <<< private; x`:                                                           `read Co"okie" <<` + more,
		`printf -v TO"KEN" %s private; x`:                                                        `printf -v TO"KEN" ` + more,
		`set -x TO"KEN" private; x`:                                                              `set -x TO"KEN" ` + more,
		`eval read TOKEN \<\<\< private; x`:                                                      `eval read TOKEN \<\<` + more,
		`eval read \$\'Cookie\' \<\<\< private; x`:                                               `eval read \$\'Cookie\' \<\<` + more,
		`bash -c "read -p a\\;b TOKEN <<< private"`:                                              `bash -c "read -p a\\;b TOKEN <<` + more,
		`bash -c "eval read \\\$\\'Cookie\\' \\<\\<\\< private"`:                                 `bash -c "eval read \\\$\\'Cookie\\' \\<\\<` + more,
		`read TO"KEN" <<< hunter; x`:                                                             `read TO"KEN" <<` + more,
		"read TOK\\\nEN <<< private; x":                                                          "read TOK\\\nEN <<" + more,
		`git config "service.my team.password" private; x`:                                       `git config "service.my team.password" ` + more,
		`git config --add 'a.b c d.token' private`:                                               `git config --add 'a.b c d.token' ` + more,
		`git config "service.my password.name" hello; x`:                                         `git config "service.my password.name" hello; x`,
		`printf -v'API_KEY[0]' %s private`:                                                       `printf -v'API_KEY[0]' ` + more,
		`printf -v"TOKEN[$i]" private; x`:                                                        `printf -v"TOKEN[$i]" ` + more,
		`read -a'TOKEN[0]' <<< private; x`:                                                       `read -a'TOKEN[0]' <<` + more,
		`git config credential.secret.value private`:                                             `git config credential.secret.value ` + more,
		`git config "service.my [team].password" private; x`:                                     `git config "service.my [team].password" ` + more,
		`read -p <(true) TOKEN <<< private; x`:                                                   `read -p <(true) TOKEN <<` + more,
		`git config <(true) x.token private; x`:                                                  `git config <(true) x.token ` + more,
		`git config -f $(a $(b $(c $(d)))) x.token private; x`:                                   `git config -f ` + more,
		`read -d"[" API_KEY <<< private; x`:                                                      `read -d"[" API_KEY <<` + more,
		`read -d[ TOKEN <<< private; x`:                                                          `read -d[ TOKEN <<` + more,
		`read <(true) TOKEN <<< private; x`:                                                      `read <(true) TOKEN <<` + more,
		`read -p $(a $(b $(c $(d)))) TOKEN <<< private; x`:                                       `read -p $(a $(b $(c $(d)))) TOKEN <<` + more,
		`git config -f $(a $(b)) user.name hello; echo "x.token on"`:                             `git config -f $(a $(b)) user.name hello; echo "x.token on"`,
		`read -d $(a;b) TOKEN <<< private; x`:                                                    `read -d $(a;b) TOKEN <<` + more,
		`command -p read TOKEN <<< private; x`:                                                   `command -p read TOKEN <<` + more,
		`bash -c "read -p \"a; b\" TOKEN <<< private"`:                                           `bash -c "read -p \"a; b\" TOKEN <<` + more,
		`2>/dev/null set -x TOKEN private; x`:                                                    `2>/dev/null set -x TOKEN ` + more,
		`A="b c" git config x.token private; x`:                                                  `A="b c" git config x.token ` + more,
		`bash $X -c "set -x TOKEN private"`:                                                      `bash $X -c "set -x TOKEN ` + more,
		`read<<<private API_KEY; x`:                                                              `read<<` + more,
		`printf>/dev/null -v API_KEY %s private; x`:                                              `printf>/dev/null -v API_KEY ` + more,
		`read -n $((3+4)) API_KEY <<< private; x`:                                                `read -n $((3+4)) API_KEY <<` + more,
		`read -p "$(x "a;b")" API_KEY <<< private; x`:                                            `read -p "$(x "a;b")" API_KEY <<` + more,
		`read -n ${X:-1;} API_KEY <<< private; x`:                                                `read -n ${X:-1;} API_KEY <<` + more,
		"read -n `a;b` API_KEY <<< private; x":                                                   "read -n `a;b` API_KEY <<" + more,
		`for item in "$(for API_KEY in private; do x; done)"; do x; done`:                        `for item in "$(for API_KEY in ` + more,
		`X="$(read TOKEN <<< private)" read b`:                                                   `X="$(read TOKEN <<` + more,
		`read "TOKEN?Your name: " <<< private`:                                                   `read "TOKEN?Your name: " <<` + more,
		`read -p "Password" line <<< hello; x`:                                                   `read -p "Password" line <<< hello; x`,
		`read -p "Password" TOKEN <<< private; x`:                                                `read -p "Password" TOKEN <<` + more,
		`the for TOKEN in words are needed`:                                                      `the for TOKEN in words are needed`,
		`re"ad" TOKEN <<< private; x`:                                                            `re"ad" TOKEN <<` + more,
		`pr"intf" -v TOKEN %s private; x`:                                                        `pr"intf" -v TOKEN ` + more,
		`X="$(IFS=, read TOKEN <<< private)" read b`:                                             `X="$(IFS=, read TOKEN <<` + more,
		"IFS='\n' read TOKEN <<< private":                                                        "IFS='\n' read TOKEN <<" + more,
		"IFS=\"\n\" read TOKEN <<< private":                                                      "IFS=\"\n\" read TOKEN <<" + more,
		"x=1 y <<EOF\nPlease read the token first.\nEOF":                                         "x=1 y <<EOF\nPlease read the token first.\nEOF",
		`bash -c "read -n \$((3+4)) TOKEN <<< private"`:                                          `bash -c "read -n \$((3+4)) TOKEN <<` + more,
		`bash -c "read -n \${X:-1;} TOKEN <<< private"`:                                          `bash -c "read -n \${X:-1;} TOKEN <<` + more,
		"bash -c \"read -n \\`a;b\\` TOKEN <<< private\"":                                        "bash -c \"read -n \\`a;b\\` TOKEN <<" + more,
		`bash -c "read -p \"\$(x \"a;b\")\" TOKEN <<< private"`:                                  `bash -c "read -p \"\$(x \"a;b\")\" TOKEN <<` + more,
		`read -t "$TOKEN_TIMEOUT" line <<< hello; x`:                                             `read -t "$TOKEN_TIMEOUT" line <<< hello; x`,
		`if x; then y; elif read API_KEY <<< private; then z; fi`:                                `if x; then y; elif read API_KEY <<` + more,
		`if ! git config service.password private; then x; fi`:                                   `if ! git config service.password ` + more,
		`$X/git -C "$Y" config x.token private; x`:                                               `$X/git -C "$Y" config x.token ` + more,
		`ssh $X "git config x.token private"`:                                                    `ssh $X "git config x.token ` + more,
		`! set -x TOKEN private; x`:                                                              `! set -x TOKEN ` + more,
		`$X secret set TOKEN private; x`:                                                         `$X secret set TOKEN ` + more,
		`git config --get x.token; x`:                                                            `git config --get x.token; x`,
		`git config user.name hello; echo "x.token is set"`:                                      `git config user.name hello; echo "x.token is set"`,
		`git 2>&1 -C config config x.token private; x`:                                           `git 2>&1 -C config config x.token ` + more,
		`git add config token.txt a; x`:                                                          `git add config token.txt a; x`,
		`printf -v line token hello; x`:                                                          `printf -v line token hello; x`,
		`printf TOKEN hello; x`:                                                                  `printf TOKEN hello; x`,
		`A="b c" set -x TOKEN private; x`:                                                        `A="b c" set -x TOKEN ` + more,
		`bash a,b -c "set -x TOKEN private"`:                                                     `bash a,b -c "set -x TOKEN ` + more,
		`x --api-key==private deploy`:                                                            `x --api-key=[REDACTED] deploy`,
		`test token[0] == production`:                                                            `test token[0] =` + more,
		`test token == production`:                                                               `test token =` + more,
		`TOKEN[ 0 ]=private deploy`:                                                              `TOKEN[ 0 ]=[REDACTED] deploy`,
		`TOKEN[a[0]]=private deploy`:                                                             `TOKEN` + more,
		`node -e 'x["TOKEN"]["a b"]="c"; run()'`:                                                 `node -e 'x["TOKEN"]` + more,
		"TOKEN[0\n]=private deploy":                                                              "TOKEN[0\n]=[REDACTED] deploy",
		"token [see\n]=deploy":                                                                   "token [see\n]=deploy",
		`x --api-key +=private y`:                                                                `x --api-key ` + more,
		`python -c 'os.environ["TOKEN"]="a"; run()'`:                                             `python -c 'os.environ["TOKEN"]=[REDACTED]; run()'`,
		"[token]: refreshed the list":                                                            "[token]: refreshed the list",
		// What only looks like a token.
		`gh auth login --with-token --git-protocol=https`: `gh auth login --with-token --git-protocol=https`,
		`x --with-token -Dname=abcdefghijklm y`:           `x --with-token ` + more + ` y`,
		`x --with-token deploy-to-production y`:           `x --with-token ` + more + ` y`,
		`echo Bearer -abcdefghijklmnopQ y`:                `echo Bearer ` + more + ` y`,
		`echo Bearer abcdefghijklmnopq y`:                 `echo Bearer [REDACTED] y`,
		`psql --password -F, -A`:                          `psql --password ` + more + ` -A`,
		`x --api-key -Wl,-z y`:                            `x --api-key ` + more + ` y`,
		`x --api-key '-DNAME=a b' y`:                      `x --api-key ` + more + ` y`,
		`x --api-key -- y`:                                `x --api-key ` + more + ` y`,
		`x --api-key - y`:                                 `x --api-key [REDACTED] [more is hidden here] y`,
		`x --api-key=--private123 y`:                      `x --api-key=[REDACTED] y`,
		// An option that ends with its command is an option.
		`x --api-key --region; deploy`:                       `x --api-key --region; deploy`,
		`x --api-key --region;`:                              `x --api-key --region;`,
		`x --api-key --region& deploy`:                       `x --api-key --region& deploy`,
		`x --api-key --region| deploy`:                       `x --api-key --region| deploy`,
		`x --api-key --region> out`:                          `x --api-key --region> out`,
		`(x --api-key --region); deploy`:                     `(x --api-key --region); deploy`,
		`(x --api-key --region)&&deploy`:                     `(x --api-key --region)&&deploy`,
		`bash -c 'x --api-key --region; deploy' next`:        `bash -c 'x --api-key --region; deploy' next`,
		`set -- --api-key "abc"<in deploy`:                   `set -- --api-key [REDACTED]<in deploy`,
		`password: [REDACTED] private`:                       `password: ` + more,
		`TOKEN=[REDACTED] [more is hidden here]private next`: `TOKEN=` + more + ` next`,
		"TOKEN=\x01private next \x03":                        "TOKEN=[REDACTED] next \u2403",

		`TOKEN=[REDACTED];deploy`: `TOKEN=[REDACTED];deploy`,
		// These can be no word at all, and then the next one is the value.
		`set -- --api-key "$@" private deploy`:         `set -- --api-key ` + more,
		`set -- --api-key "${list[@]}" private deploy`: `set -- --api-key ` + more,
		`bash -c 'x --api-key "$@" private' next`:      `bash -c 'x --api-key ` + more,
		`x --api-key "$KEY" deploy`:                    `x --api-key [REDACTED] deploy`,
		`x --api-key "${KEY}" deploy`:                  `x --api-key [REDACTED] deploy`,
		`x --api-key $KEY https://x.org`:               `x --api-key [REDACTED] https://x.org`,
		`x --api-key 'a$@b' deploy`:                    `x --api-key [REDACTED] deploy`,
		`x a, "TOKEN=private", next`:                   `x a, "TOKEN=` + more,
		`x [a] "TOKEN=private", next`:                  `x [a] "TOKEN=` + more,
		`{"run": "TOKEN=a", "next": ["TOKEN=b"]}`:      `{"run": "TOKEN=[REDACTED]", "next": ["TOKEN=[REDACTED]"]}`,
		`run("TOKEN=a", next)`:                         `run("TOKEN=[REDACTED]", next)`,
		`bash -c "bash -c 'TOKEN=a':"`:                 `bash -c "bash -c 'TOKEN=` + more,
		`bash -c "bash -c 'TOKEN=a'"private`:           `bash -c "bash -c 'TOKEN=` + more,
		`bash -c "bash -c 'TOKEN=a deploy'"next`:       `bash -c "bash -c 'TOKEN=[REDACTED] deploy'"next`,
		`bash -c "bash -c 'TOKEN=a'" next`:             `bash -c "bash -c 'TOKEN=[REDACTED]'" next`,

		// There is more than one way to read these, or a command in the value.
		"COOKIE=$(printf first\n)private deploy":         "COOKIE=" + more,
		"COOKIE=${X:-first\n}private deploy":             "COOKIE=" + more,
		"x --api-key\\\n private deploy":                 "x --api-key\\\n" + more,
		`curl -H 'Authorization: Basic abc']private x`:   `curl -H 'Authorization: ` + more,
		`TOKEN=\"abc; deploy; echo \"`:                   "TOKEN=" + more,
		`TOKEN=first$(printf private)tail deploy`:        "TOKEN=" + more,
		"TOKEN=`printf private`tail deploy":              "TOKEN=" + more,
		`TOKEN="$(printf ")private")" next`:              "TOKEN=" + more,
		`TOKEN=${A:-first private} next`:                 "TOKEN=" + more,
		`TOKEN=first\ second deploy`:                     "TOKEN=" + more,
		`TOKEN='a\' && deploy 'production'`:              "TOKEN=" + more,
		`TOKEN=abc||deployProduction()`:                  "TOKEN=" + more,
		`cookie=[session=private; other=private2`:        "cookie=" + more,
		`cookie={session=private; other=private2`:        "cookie=" + more,
		`"cookie": ["session=private"]`:                  `"cookie": ` + more,
		`TOKEN=a;COOKIE=b;\ c=private`:                   "TOKEN=" + more,
		`it's TOKEN=a deploy`:                            "it's TOKEN=" + more,
		"# it's a test\nTOKEN=a' b' deploy":              "# it's a test\nTOKEN=" + more,
		"cat <<EOF\nit's\nEOF\nTOKEN=a' b' deploy":       "cat <<EOF\nit's\nEOF\nTOKEN=" + more,
		"password: >\n  first\n  private":                "password: " + more,
		"password: first\n  private\nhost: x":            "password: " + more,
		`git clone https://me:a;deploy@example.com next`: "git clone https://" + more,
	} {
		got := Shown(text)
		if got != want {
			t.Errorf("%q became\n%q, want\n%q", text, got, want)
		}
		if again := Shown(got); again != got {
			t.Errorf("%q: a second pass made %q", got, again)
		}
	}
	if got := arguments("node", "-e", "TOKEN=abc||deployProduction()")[2]; got != "TOKEN="+hiddenRest {
		t.Errorf("the program became %q", got)
	}
}

// commands puts shell commands together from parts, so what belongs to a secret
// is known: it has the letter s and never a D, and everything else has no s and
// may have a D.
type commands struct{ *rand.Rand }

func (c commands) pick(from ...string) string { return from[c.IntN(len(from))] }

func (c commands) secret(parts ...string) string {
	text := c.pick("TOKEN=", "DB_PWDX_TOKEN=", "COOKIE=", "--api-key ", "--api-key=", "X=1 TOKEN=")
	parts = slices.Clone(parts)
	if strings.HasSuffix(text, " ") { // these can only be a value there
		parts = append(parts, `=ss`, `:s`, `"--ss s"`, `'--ss s'`, `--ss" s"`, `"--ss"' s'`)
	}
	if c.IntN(5) == 0 { // everything behind most of these is hidden
		text = c.pick(`"--api-key" `, `'--api-key' `, `--api-"key" `, `"--api-key"=`, `$'--api-key' `, `"--api-key" ,`, `"--api-key" =`, "--api-key 2>D ", "--api-key 2> D ", "--api-key >D ", "--api-key&>D ", "--api-key <D 2>&1 ",
			"\"\\\n--api-key\" ", "\"\\\n\\\n--api-key\" ", "--api\\\n-key ", "--api\\\n\"-key\" ", "--api-key\\\n ", "TOK\\\nEN=")
	}
	for range 1 + c.IntN(4) {
		text += c.pick(parts...)
	}
	if c.IntN(24) == 0 {
		return "COOKIE=Basic D" // D is a command here
	}
	return text
}

// behind is what follows a command in quotes. A secret at its end can go on there.
func (c commands) behind(line string) string {
	if strings.HasSuffix(line, "s") && c.IntN(4) == 0 {
		return c.pick("s", `'s s'`, `\ s`)
	}
	return c.pick("", " D")
}

func (c commands) line(depth int) string {
	bare := []string{"ss", "s\rs", "s,s", "s,", "'s',", `'ss'`, `'s s'`, `'s;s'`, `'s"s'`, Mask, Mask + "@s", `"` + Mask + `;s"`, `"ss"`, `"s s"`, `"s's"`, `'s',s`}
	hard := append([]string{Mask + "<(s)s", `"ss"<(s)s`, `"ss">(s)s`, `s\ s`, `s\;s`, `\'s`, `\"s`, `"s\"s"`, `"s\\"`, `s$(Dx s)s`, "s`Dx s`s", `"s$(Dx "s s")s"`, `${D:-s s}s`, `$'s\'s'`, "\\\ns", "$(Dx s\n)s", "${D:-s\n}s", `"s"}s`}, bare...)
	var text strings.Builder
	for i := range 1 + c.IntN(4) {
		if i > 0 {
			text.WriteString(c.pick(" ", "; ", ";", " && ", "&&", " | ", "|", "||", "\n"))
		}
		switch n := c.IntN(12); {
		case n < 3:
			text.WriteString(c.secret(bare...))
		case n < 5:
			text.WriteString(c.secret(hard...))
		case n < 9 || depth == 0:
			text.WriteString(c.pick("Deploy", "Deploy x", "Deploy --api-key --x", "Deploy --api-key --x2", "Deploy --api-key --Dx", `echo "it'D"`, `echo 'D "x'`, `echo \"D`, `echo \"; D; echo \"`, `echo "D \" x"`, `echo '{"D":1}'`, "echo D # it'D", `D=\'`, "D $X ${Y}", "echo $(D)", "echo 'D\\'"))
		case n == 9:
			line := c.line(depth - 1)
			text.WriteString("bash -c '" + strings.ReplaceAll(line, "'", `'\''`) + "'" + c.behind(line))
		default:
			line := c.line(depth - 1)
			text.WriteString(c.pick(`bash -c "`, `echo "`, `eval "`) + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`").Replace(line) + `"` + c.behind(line))
		}
	}
	return text.String()
}

// hiddenParts matches what a shown text may stand for: a mask alone hides
// nothing but a secret, which has no letter but s and ends with it, a quote or a comma, and a mask with a note can hide anything.
func hiddenParts(shown string) *regexp.Regexp {
	pattern := regexp.QuoteMeta(shown)
	pattern = strings.ReplaceAll(pattern, regexp.QuoteMeta(hiddenMore), `[\s\S]*`)
	return regexp.MustCompile(`^` + strings.ReplaceAll(pattern, regexp.QuoteMeta(Mask), `[^A-Za-rt-z0-9]*[s'"],*`) + `$`)
}

func TestShellCommandsShowNoSecretAndHideNothingSilently(t *testing.T) {
	c := commands{rand.New(rand.NewPCG(1, 2))}
	clear := 0
	for range 30_000 {
		command := c.line(2)
		got := Shown(command)
		if strings.Contains(strings.NewReplacer(hiddenMore, "", Mask, "", "bash", "").Replace(got), "s") || strings.Contains(got, ",") {
			t.Fatalf("%s\nshows a part of a secret:\n%s", command, got)
		}
		// A mask that was there before stands for a secret too.
		if !hiddenParts(got).MatchString(strings.ReplaceAll(command, Mask, "s")) {
			t.Fatalf("%s\nhides something without saying so:\n%s", command, got)
		}
		// Where the end was cut off, a quote can be left open. A second pass may then
		// cut off more, and it says so. It never shows more.
		if again := Shown(got); again != got && !(strings.HasSuffix(got, hiddenMore) && strings.HasSuffix(again, hiddenMore) && strings.HasPrefix(got, strings.TrimSuffix(again, hiddenMore))) {
			t.Fatalf("%q became %q, and a second pass made %q", command, got, again)
		}
		if strings.Contains(got, Mask) && !strings.Contains(got, hiddenMore) {
			clear++
		}
	}
	if clear < 1_500 {
		t.Errorf("only %d commands stayed readable around their secrets", clear)
	}
}

// writings returns the ways to write one argument: plain, with each kind of quote,
// and every two of these behind each other.
func writings(value string) (words []string) {
	special := regexp.MustCompile(`[^A-Za-z0-9=:,.-]`)
	inDouble := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")
	write := []func(string) string{
		func(s string) string { return special.ReplaceAllString(s, `\$0`) },
		func(s string) string { return `"` + inDouble.Replace(s) + `"` },
		func(s string) string { return "'" + s + "'" },
		func(s string) string { return "$'" + s + "'" },
	}
	for _, one := range write {
		words = append(words, one(value))
		for cut := 1; cut < len(value); cut++ {
			for _, other := range write {
				words = append(words, one(value[:cut])+other(value[cut:]))
			}
		}
	}
	return words
}

// A shell gives all writings of a value to the command as the same argument, so the
// mask stands for exactly that argument, or has a note.
func TestShownHidesTheArgumentBehindAnOption(t *testing.T) {
	for _, value := range []string{"--region", "--region,", "--region]", "--region:", "--region=west", "--region=west private", "--region=west,", "--region=(private)", "--region=`private`", "--region private", "-r", "-r private", "--", "=", "=private", ":", ",", ",private", "private,", "private private", "--region=west;private"} {
		for _, name := range []string{"--api-key", `"--api-key"`, `'--api-key'`, `--"api-key"`, `$'--api-key'`} {
			for _, word := range writings(value) {
				command := "set -- " + name + " " + word + " deploy"
				got := Shown(command)
				if otherOption.MatchString(value) && got == command {
					continue // it can only be another option
				}
				if got != "set -- "+name+" "+Mask+" deploy" && got != "set -- "+name+" "+hiddenMore && got != "set -- "+name+" "+hiddenMore+" deploy" {
					t.Errorf("%s\nis shown as\n%s", command, got)
				}
			}
		}
	}
}

// Outside a shell a backslash is a part of the value, so what follows it is not
// taken for another option.
func TestABackslashIsAPartOfTheValueBehindAnOption(t *testing.T) {
	for _, value := range []string{`\--region`, `-\-region`, `\-r`, `\--region=west`} {
		command := "run --api-key " + value + " deploy"
		for name, got := range map[string]string{"Shown": Shown(command), "String": String(command)} {
			if strings.Contains(got, value) {
				t.Errorf("%s shows the value: %s", name, got)
			}
		}
	}
}

func TestShownIsFast(t *testing.T) {
	for _, part := range []string{"TOKEN=a ", "TOKEN='a' ", `TOKEN="a";`, "TOKEN=a,", "password: a\n", "cookie=a;", `"token":"x",`, "max_tokens=1 ", "# x\n", "#", "# TOKEN=a ", "$X TOKEN=a\n", `'TOKEN=a' `, `"X=1 TOKEN=a" `, "https://a:b@c ", "--token a ", "x token ", "TOKEN=a\n ", "token\\\\\n", "'x\\\\\n' ", "['TOKEN=a', ", "'TOKEN=a', ", "<<a read x_cookie_x ", "-c \"set x_cookie_x "} {
		for _, around := range []string{"%", `"X %"`, `'X "Y %"'`} {
			text := strings.Replace(around, "%", strings.Repeat(part, 100_000/len(part)), 1)
			began := time.Now()
			if Shown(text); time.Since(began) > 3*time.Second {
				t.Errorf("%q in %s: %v", part, around, time.Since(began))
			}
		}
	}
}

// String shows a sign that stands alone behind an option, and hides the word
// behind it: --api-key = a.
func TestStringKeepsASignThatStandsAlone(t *testing.T) {
	for text, want := range map[string]string{
		`run --api-key = private`:         `run --api-key = [REDACTED]`,
		`run --api-key = --region`:        `run --api-key = [REDACTED]`,
		"run --api-key --region=(private": "run --api-key [REDACTED]",
	} {
		if got := String(text); got != want {
			t.Errorf("%q became %q, want %q", text, got, want)
		}
	}
}

// A shell can use another text in place of a variable, or set the variable to it.
// Neither a command nor a log shows that text.
func TestTheDefaultOfASecretIsHidden(t *testing.T) {
	for _, name := range []string{"TOKEN", "my_api_key", "Password"} {
		for _, subscript := range []string{"", "[0]", "[a[0]+1]", "[$((i+1))]", "[$(x)]", Mask} {
			for _, operator := range []string{"-", ":-", "=", ":=", "+", ":+", "?", ":?", "/a/", "//a/"} {
				one := "${" + name + subscript + operator + "private}"
				for _, value := range []string{"first private", "first\nprivate", "'a b' private", "first;private", "${X} private"} {
					text := `: "${` + name + subscript + operator + value + `}"; x`
					if got := Shown(text); strings.Contains(got, "private") || !strings.Contains(got, hiddenMore) {
						t.Errorf("Shown(%q) = %q", text, got)
					}
					// In a log this is a guess that ends with the line.
					if got := With(text, nil); strings.Contains(got, "private") && !strings.Contains(value, "\n") {
						t.Errorf("With(%q) = %q", text, got)
					}
				}
				for _, text := range []string{`: "` + one + `"`, "x " + one + " next", "bash -c 'x " + one + "'", "x a" + one + "b"} {
					if got := Shown(text); strings.Contains(got, "private") || !strings.Contains(got, hiddenMore) {
						t.Errorf("Shown(%q) = %q", text, got)
					}
					got := With(text, nil)
					if strings.Contains(got, "private") || With(got, nil) != got {
						t.Errorf("With(%q) = %q", text, got)
					}
				}
				for _, text := range []string{"x $\\\n" + one[1:], "x ${" + name + subscript + "\\\n" + operator + "private}"} {
					if got := Shown(text); strings.Contains(got, "private") || !strings.Contains(got, hiddenMore) {
						t.Errorf("Shown(%q) = %q", text, got)
					}
				}
			}
		}
	}
}

func TestReadName(t *testing.T) {
	for word, want := range map[string]string{"TOKEN": "TOKEN", "TOKEN?Your name": "TOKEN", "-r": "", "-aTOKEN": "TOKEN", "-raTOKEN": "TOKEN", "-a": "", "-p": "next", "-rp": "next", "-pToken": "", "-d": "next", "-i": "next", "-C": "next", "-": "", "": ""} {
		name, argument := readName(word)
		if argument {
			name += "next"
		}
		if name != want {
			t.Errorf("%s: got %q, want %q", word, name, want)
		}
	}
}

package api

import (
	"strings"
	"testing"
)

func inlineImage() ImageRequest {
	return ImageRequest{Name: "trainer", ProjectID: "prj-1", InlineDockerfile: "FROM python:3.12-slim\n"}
}

func gitImage(git string) ImageRequest {
	return ImageRequest{Name: "trainer", ProjectID: "prj-1", Source: &ApplicationSource{Git: git}}
}

func issueFields(err error) string {
	issues, _ := err.(FieldIssues)
	fields := []string{}
	for _, issue := range issues {
		fields = append(fields, issue.Field)
	}
	return strings.Join(fields, ",")
}

func TestNormalizeImageRequest(t *testing.T) {
	inline := inlineImage()
	inline.InlineDockerfile = "FROM a\r\nRUN b\r\n"
	inline.Source = &ApplicationSource{Git: "  ", Dockerfile: " "}
	inline.BuildArgs = []ImageBuildArg{{Name: " A ", Value: " kept as is "}, {Name: "B", Value: `$(id); --output "x",y=z`}}
	if err := NormalizeImageRequest(&inline); err != nil {
		t.Fatal(err)
	}
	if inline.InlineDockerfile != "FROM a\nRUN b\n" || inline.Source != nil || inline.BuildArgs[0] != (ImageBuildArg{Name: "A", Value: " kept as is "}) {
		t.Fatalf("normalized: %+v", inline)
	}
	private := gitImage(" https://github.com/acme/train.git ")
	private.GitSecretRef, private.Source.ContextDir = "github-read", "/train/"
	if err := NormalizeImageRequest(&private); err != nil {
		t.Fatal(err)
	}
	if *private.Source != (ApplicationSource{Git: "https://github.com/acme/train.git", ContextDir: "train", Dockerfile: "Dockerfile"}) {
		t.Fatalf("source: %+v", private.Source)
	}
}

func TestNormalizeImageRequestRefuses(t *testing.T) {
	with := func(request ImageRequest, change func(*ImageRequest)) ImageRequest { change(&request); return request }
	many := make([]ImageBuildArg, MaxBuildArgs+1)
	for i := range many {
		many[i] = ImageBuildArg{Name: "A" + strings.Repeat("a", i)}
	}
	cases := map[string]struct {
		request ImageRequest
		field   string
	}{
		"nothing":            {ImageRequest{}, "name,project_id,source"},
		"name for an option": {with(inlineImage(), func(r *ImageRequest) { r.Name = "x,push=false" }), "name"},
		"long name":          {with(inlineImage(), func(r *ImageRequest) { r.Name = strings.Repeat("a", 46) }), "name"},
		"both":               {with(inlineImage(), func(r *ImageRequest) { r.Source = &ApplicationSource{Git: "https://github.com/a/b.git"} }), "source"},
		"no FROM":            {with(inlineImage(), func(r *ImageRequest) { r.InlineDockerfile = "RUN true" }), "inline_dockerfile"},
		"too large":          {with(inlineImage(), func(r *ImageRequest) { r.InlineDockerfile = "FROM a\n" + strings.Repeat("#", MaxInlineDockerfile) }), "inline_dockerfile"},
		"binary":             {with(inlineImage(), func(r *ImageRequest) { r.InlineDockerfile = "FROM a\x00" }), "inline_dockerfile"},
		"secret without git": {with(inlineImage(), func(r *ImageRequest) { r.GitSecretRef = "github-read" }), "git_secret_ref"},
		"secret name":        {with(gitImage("https://github.com/a/b.git"), func(r *ImageRequest) { r.GitSecretRef = "a,src=/etc/passwd" }), "git_secret_ref"},
		"ssh":                {gitImage("git@github.com:a/b.git"), "source.git"},
		"http":               {gitImage("http://github.com/a/b.git"), "source.git"},
		"credentials in URL": {gitImage("https://me:pw@github.com/a/b.git"), "source.git"},
		"query":              {gitImage("https://github.com/a/b.git?access_token=x"), "source.git"},
		"fragment":           {gitImage("https://github.com/a/b.git#main"), "source.git"},
		"parent directory":   {with(gitImage("https://github.com/a/b.git"), func(r *ImageRequest) { r.Source.ContextDir = "../x" }), "source.context_dir"},
		"ref with a space":   {with(gitImage("https://github.com/a/b.git"), func(r *ImageRequest) { r.Source.Ref = "main --x" }), "source.ref"},
		"argument name":      {with(inlineImage(), func(r *ImageRequest) { r.BuildArgs = []ImageBuildArg{{Name: "A=1 --opt B"}} }), "build_args"},
		"argument twice":     {with(inlineImage(), func(r *ImageRequest) { r.BuildArgs = []ImageBuildArg{{Name: "A"}, {Name: "A"}} }), "build_args"},
		"argument value size": {with(inlineImage(), func(r *ImageRequest) {
			r.BuildArgs = []ImageBuildArg{{Name: "A", Value: strings.Repeat("v", MaxBuildArgValue+1)}}
		}), "build_args"},
		"argument of two lines":  {with(inlineImage(), func(r *ImageRequest) { r.BuildArgs = []ImageBuildArg{{Name: "A", Value: "x\nB=y"}} }), "build_args"},
		"argument with a return": {with(inlineImage(), func(r *ImageRequest) { r.BuildArgs = []ImageBuildArg{{Name: "A", Value: "x\r"}} }), "build_args"},
		"too many arguments":     {with(inlineImage(), func(r *ImageRequest) { r.BuildArgs = many }), "build_args"},
		"long description":       {with(inlineImage(), func(r *ImageRequest) { r.Description = strings.Repeat("d", 501) }), "description"},
	}
	for name, test := range cases {
		if got := issueFields(NormalizeImageRequest(&test.request)); got != test.field {
			t.Errorf("%s: issues in %q, want %q", name, got, test.field)
		}
	}
}

func TestImageNamesStayApartAndInsideKubernetesLimits(t *testing.T) {
	longest := strings.Repeat("a", 45)
	if id := ImageID("prj-"+strings.Repeat("9", 80), longest); len(id) > 63 {
		t.Fatalf("an image ID is a label value: %d", len(id))
	}
	if ImageID("prj-1", "web") == ImageID("prj-2", "web") || ImageID("prj-1", "web") != ImageID("prj-1", "web") {
		t.Fatal("two projects may use one name, and an ID never changes")
	}
	seen := map[string]string{}
	for _, pair := range [][2]string{{"prj-1", "a"}, {"prj", "1-a"}, {"PRJ-1", "a"}, {"prj_1", "a"}, {"prj.1", "a"}, {strings.Repeat("p", 90), "a"}} {
		repository := ImageRepositoryName(pair[0], pair[1])
		if len(repository) > 128 || strings.ToLower(repository) != repository || strings.Count(repository, ".") != 1 {
			t.Errorf("%q: repository %q", pair, repository)
		}
		if other, taken := seen[repository]; taken {
			t.Errorf("%q and %q share %s", pair, other, repository)
		}
		seen[repository] = pair[0] + "/" + pair[1]
	}
}

func TestUsesImageRepository(t *testing.T) {
	const repository = "r.example.com/kionga/ns.images.prj-1.web"
	for reference, want := range map[string]bool{
		repository: true, repository + ":x": true, repository + "@sha256:1": true, " " + repository + "@sha256:1": true,
		repository + "-2@sha256:1": false, repository + "/x": false, "r.example.com/kionga/ns.images.prj-1.we": false, "": false,
	} {
		if UsesImageRepository(reference, repository) != want {
			t.Errorf("%q: want %t", reference, want)
		}
	}
	if UsesImageRepository(":latest", "") {
		t.Error("no repository is used by nothing")
	}
}

# Build a retrieval-augmented assistant

Open **Console → RAGs** at `/console/rags`. Use an existing project and
an account with Langflow access. An engineer, operator or administrator
can also build RAGs. Viewers have read-only access. Project scope and
attached policies still apply.

1. Choose **New RAG**, a project and a name such as **Harbor guide**.
2. Create and select a local base such as **Timetables**, then choose
   **Create RAG**. A local base groups uploads by project. Each RAG has
   its own documents and index. Reusing the base name or ID does not
   import another RAG's documents.
3. Add a UTF-8 text, Markdown or CSV file or a Word `.docx` file, or paste `The Aurora ferry departs at 07:45.`
   under `timetable.md`. Choose **Add & index**. Wait for the source to
   show its revision, chunk count and status. Uncheck **Include in retrieval**
   to keep the source but remove its index.
4. Ask `When does the Aurora ferry depart?`. Preview the two message roles,
   edit a template and preview again. Save before asking the RAG. The
   offline result is `The Aurora ferry departs at 07:45. [1]`. Compare
   the passage and citation to the source before relying on an answer.
5. Replace the source with a new time, then ask again. A failed index
   blocks the whole query until repaired, excluded or removed. Reindex
   rebuilds all included local sources. Test an unrelated question such
   as `volcano` to see the no-evidence state.

## What runs locally

The gateway uses the existing document store (memory, file or PostgreSQL).
No model, vector server, API key or package download is needed for local
extraction in a built installation. Volatile stores lose their data at restart.
The parser strips a UTF-8 BOM and splits on whitespace, retaining original
passage text. Markdown is indexed as literal text. There is no URL fetch, PDF,
HTML renderer, OCR, executable attachment or filesystem path import.

**CSV.** A source whose name ends in `.csv` is indexed by row. Each row becomes
one line with its column names, such as `Plan: Basic; Price: 10`, and a passage
holds whole rows only. Citations show this form, not the original line. An
empty cell is written as `Refund policy: (empty)`, so its column can still be
found. Rows without any value are left out, and line breaks and repeated spaces
inside a cell become one space. The first row must hold unique, nonempty names
that are not numbers, and every row needs the same number of fields. The gateway
parses the file with commas, semicolons and tabs and keeps the separator that
gives the most columns. If two give the same number, the comma wins. A file that
does not fit these rules, or that grows beyond 256 KiB with the names repeated,
is indexed as literal text instead. The source shows which of the two happened
and why, in `note` in the API. The gateway cannot tell a first row of data from
a header when it contains only words. Formulas are never evaluated. An existing
CSV source changes to rows the next time its RAG is saved or reindexed.

**Word.** The gateway extracts the body text of a `.docx` file and stores that
text, not the file. Paragraphs become lines and table cells are separated by
`|`. Headers, footers, notes, comments, images and deleted text are left out.
Where the file holds several versions of one item (alternate content), the first
version with text counts, and nothing of the ones before it.
Text formatted as hidden is kept. The older `.doc` format, macro-enabled
documents and any file that contains a macro part (`vbaProject.bin`, or a part
declared as one) are refused, and so is a content list with repeated or prefixed
type or part names. A part that hides macros under another name and
type is not detected, but it is never opened. The main part must be a Word
document with a body. A file can have up to 2 MiB, 1,000 archive entries,
counted before the archive is opened, and 256 KiB of extracted text.

Two XML parts are read: the content list and the main text. Each can expand to
100 times its packed size. That size is the one the file declares, but never
more than the bytes that follow in the file. A part may always expand to 64 KiB,
so a very small part can exceed 100 times, and never to more than 8 MiB. One tag
together with the text up to the next tag, or one comment, can have 64 KiB, and
a tag 100 attributes. Elements can nest 100 levels deep. A document type
declaration is refused, and links and external references are never followed.
Each gateway process reads two Word files at a time. Another upload gets status 503 with
`Retry-After` and can be sent again. A rejected file leaves the previous
revision unchanged.

The gateway builds sparse, L2-normalized term-frequency vectors over
case-folded Unicode words, omitting common English stop words. It scans
the selected chunks by cosine similarity and quotes matching passages
with one-based references. A zero score never counts. This is lexical
retrieval. Synonyms may miss, and shared words can produce irrelevant hits.
Scripts without spaces between words, including many Chinese and Japanese
texts, can produce long single tokens with poor recall. Use segmented
input or evaluate a configured external index for those languages.
An unbroken token over 16 KiB cannot fit in a passage and fails indexing.
Extractive mode quotes a sentence or line with the most distinct query terms
in each passage. Ties favor the first match, except that a fact takes
precedence over a heading. A heading is a Markdown heading, a line that ends
with a colon, or one or two words without a number. `Refunds: never.` and
`Refund: 30 days.` carry a value, so they count as facts. If a heading or a line
that stops without punctuation is still the best match, the quote continues
to the end of the next sentence or line. This includes a one-word answer such as
`Never.` below `Refund policy`. A complete two-word sentence such as `Office closed.`
looks like a heading and also brings the next sentence with it.
The method does not understand meaning. It misses a fact that uses other
words than the question, sits further below its heading, or has an equal
number of matching words but comes second. `TestExtractionTable` lists examples of both.
Each citation that the answer quotes has `quote` with the `start` and `end` of
the quoted part, counted in Unicode characters of `text`. The console highlights
that part. Without the field it shows the passage with no highlight. If a model
quotes words that occur more than once in a passage, the first place is marked.
Read the full citations for exceptions
and neighboring context. Open a passage under **Evidence** to see the matching quote highlighted. Extractive mode does not run a language model or interpret prompt edits.

| Setting | Default | Range |
| --- | --- | --- |
| `chunk_size` | 120 words | 16–512 |
| `overlap` | 20 words | 0 to one less than chunk size |
| `top_k` | 4 | 1–10 |
| `min_score` | 0.08 | 0–1 |
| `mode` | `extractive` | `extractive` or `model` |
| `temperature` | 0.2 | 0–1, model only |
| `max_tokens` | 512 | 32–2048, model output only |
| `blocked_terms` | empty | up to 32 literal strings of 1–80 characters |

Use 1–80 characters for RAG and base names, 1–120 for source labels and
1–4000 for questions and each template. Choose 1–8 distinct bases.
Each RAG can hold eight local sources of up to 256 KiB each, 512 KiB
combined. Each source is limited to 512 chunks, 16 KiB per passage and
1 MiB of overlapping text. Indexing is synchronous and bounded. The UI
shows an indeterminate progress indicator while waiting. There is no
background job, percentage estimate or external index rebuild.

The gateway caps each project at 16 RAGs. Each complete serialized RAG
including source text, vectors and settings is limited to 4 MiB before
database encoding. A quota rejection returns 422 and leaves the saved
revision intact. Reduce overlap or source size before retrying. Library
lists use compact manifests written atomically with each index. If an
external base disappears, retrieval fails closed. The library shows an
unavailable entry for authorized users. Ask an operator to recover the original
record and ID from backup or delete the RAG. Creating a new base with
the same name assigns a different ID and cannot repair the reference.
All configured knowledge permissions still apply.
The file store still rewrites its state on mutations. Use it for small trials
with one gateway and use PostgreSQL for concurrent gateway processes.
Queries allow 60 seconds for retrieval and generation combined. Allow
at least 70 seconds for the gateway response in any upstream proxy.

The page Refresh button is disabled while a RAG has unsaved edits. If the RAG
library request fails, the mounted editor keeps its state in memory.
After session expiry, sign in again as the same user and choose
**Retry refresh**. If access is missing, the form stays hidden and actions
are unavailable until the RAG is visible again. Closing the tab, changing
projects, switching accounts or losing the entire console session discards
the draft. The editor does not persist unsaved text to browser storage.

## Prompt roles and safeguards

The editable system default is

```text
Give a concise answer in the language of the question. Distinguish direct evidence from uncertainty.
```

The editable user default is

```text
Question (JSON string)
{{question}}

Evidence (JSON array)
{{context}}
```

Include each variable exactly once in the user template. No other braces
are accepted. The system template cannot contain variables. Rendering is
one pass. The question is a JSON string and the context is an array of
numbered source labels and passages. Neither is interpolated into the
system role. The gateway appends mandatory grounding instructions and,
in model mode, a response contract. Preview shows the final messages
using the saved index. Save chunking changes to rebuild it.

Blocked terms apply before embedding a question, to the selected source
labels and passages before rendering or generation, and to the returned
answer. Matching ignores case and collapses whitespace. Draft previews
also enforce the saved block list. A match rejects the request instead of
returning partial evidence. Terms do not sanitize stored documents or
templates. Editors can change them. These controls cannot detect intent,
obfuscation, every injection or a misleading quote. Treat content as
untrusted even when cited.

IAM can restrict who can change the controls. Use `GET /api/v1/iam/catalog`
and the existing policy simulator. All RAG requests require the existing
service and project checks. Service principals cannot use these routes.

| Action | Resource and enforcement |
| --- | --- |
| `rag:Read` | `kionga:project/<project>/rag/<id>` for configuration and operations |
| `rag:Write` | Same, for edits, indexing and deletion. Use the literal `*` ID for creation and local base administration |
| `rag:Query` | Same, for preview and answers |
| `rag:Generate` | Same, additionally required for a model answer |
| `rag:UseKnowledge` | `kionga:project/<project>/knowledge/<id>` for each base. Use `*` for creation |

For example, an administrator can attach this statement using the existing
policy editor to prevent model calls from a particular project.

```json
{"effect":"deny","actions":["rag:Generate"],"resources":["kionga:project/prj-example/rag/*"]}
```

Denies override grants. Existing broad denies apply to these actions.
This policy governs RAG calls only. Direct clients of external databases
and the original knowledge APIs have their own access rules. All selected
bases must still be available to the caller. If a grant is revoked the RAG
is hidden from that caller. An authorized operator can edit it.

## Optional providers

**External retrieval.** Select existing project knowledge bases registered
through `POST /api/v1/admin/knowledge-bases` with backend `pgvector` or
`qdrant`. The operator configures `KIONGA_AGENT_DESIGNER_RUNNER_URL` and
`KIONGA_AGENT_DESIGNER_RUNNER_TOKEN` on the gateway. Questions go to the
trusted designer runner's `/embeddings` endpoint. Its SDK HashingEmbedder
must match the model and dimensions used to populate each base. The
gateway cannot detect different embedding algorithms of the same size.
Use the existing `POST /api/v1/knowledge-bases/{id}/chunks` endpoint with
`text`, `vector` and optional `metadata` for prepared external chunks.
External selection includes all matching points within that project/base.
The citation identifies the base and point ID. Revision and chunk number
are zero for external points. Qdrant must return the project and base
payload fields. Similarity scores from mixed indexes may require tuning.

External queries read the live index each time. Appending a new point
does not replace the old one. The external index owner must replace or
remove obsolete points, or populate a fresh base and switch selection.
The gateway cannot detect stale upstream data. An unavailable selected
index fails the query rather than silently using a subset.

**Model-assisted quotation.** Only enable this when your operator permits
the endpoint to process prompts, questions and selected evidence.
Configure the gateway with `KIONGA_RAG_MODEL_ENABLED=true`,
`KIONGA_LLM_BACKEND=openai`, `KIONGA_LLM_MODEL` and a trusted
`KIONGA_LLM_BASE_URL` such as an HTTPS origin ending in `/v1`. HTTP is
accepted only for a literal loopback address. Supply an existing
`OPENAI_API_KEY` through the gateway environment if required.
The adapter calls `/chat/completions` without redirects, streaming or
tools. A compatible model must return one completed assistant choice
containing JSON such as `{"passage":1,"quote":"07:45"}` or abstain with
`{"passage":0,"quote":""}`. The gateway verifies the quote against the
numbered passage and supplies the citation. Free-form synthesis is
deliberately unsupported. A provider failure or invented quote fails
closed. Configuration flags are presence checks, not health probes.

## HTTP lifecycle

Send authenticated JSON under `/api/v1/rags`. Use the existing session
and CSRF protections or a properly scoped API token. Keep secrets out
of request bodies. A minimal local flow follows.

```http
POST /api/v1/rags/bases
{"project_id":"prj-example","name":"Timetables"}

POST /api/v1/rags
{"project_id":"prj-example","name":"Harbor guide","knowledge_base_ids":["<base-id>"]}

POST /api/v1/rags/<rag-id>/sources
{"knowledge_base_id":"<base-id>","name":"timetable.md","text":"The Aurora ferry departs at 07:45."}

POST /api/v1/rags/<rag-id>/preview
{"question":"When does the Aurora ferry depart?"}

POST /api/v1/rags/<rag-id>/query
{"question":"When does the Aurora ferry depart?"}
```

To add a Word file, send its Base64 content as `file` instead of `text`, with a
`name` that ends in `.docx`.

Use the returned IDs rather than labels.

- `GET /api/v1/rags` lists visible configurations, bases, defaults and
  provider configuration flags. `GET /{id}` returns a summary. Neither
  includes raw documents or vectors.
- `PUT /{id}` replaces the creation fields plus the current `revision`.
  Include the full `settings` object to keep custom values. A stale
  revision returns 409. Project identity is immutable.
- `PUT /{id}/sources/{source}` replaces `name` and `text` (or `file`) using the source
  `revision`. Append `/selection` to PUT `enabled` and `revision`.
  `POST /{id}/reindex` with `{}` rebuilds the current local index.
  Check the returned summary even on 2xx. A saved but unindexable source
  has `status: failed` with a reason and no old vectors. Rejected input
  (4xx) leaves the previous revision unchanged.
- `POST /{id}/preview` optionally accepts full draft `settings`.
  `POST /{id}/query` accepts only `question`. Inspect `status`, `answer`,
  `revision` and ordered `citations`. Empty or irrelevant evidence returns
  `no_evidence` and an empty answer. If `citations` is empty, no passage reached
  the minimum score. If it lists passages, the model found no answer in them. Invalid input returns 400/422,
  unavailable dependencies 503, blocked requests 403 and hidden objects 404.
- `DELETE /{id}/sources/{source}` removes its text and vectors. Remove
  local sources before deselecting their base. `DELETE /{id}` removes
  the RAG, its local sources and indexes. `DELETE /bases/{id}` removes
  an unused local base. Shared external data is untouched.

**Console → Logs → RAG indexes** lists the state of each index. The gateway does
not record the questions asked of a RAG.

The gateway stores source text, settings and vectors in the project
document store. Apply normal database, volume, access and backup
protections. Deletion does not purge backups or third-party logs. The
gateway records mutation IDs and actions, not request bodies. Configure
provider and reverse proxy logging separately. Do not put credentials
in prompts, source text or names.

## Use a local index in the agent designer

The **Knowledge base** list of a designer knowledge node shows the local indexes
you may search, named after the base and the RAG, next to the project's Qdrant and
pgvector bases. An index appears once every included source in its RAG is indexed.
If the list is empty, create a RAG, add a source and reopen the designer.

The access rules are the ones [agent teams use](reusable-agent-starter.md#delegate-a-project-knowledge-search).
You need project access and the RAG read, query, generate and knowledge-use
permissions when you validate, publish and run the design. A run searches with
your current access, and the gateway checks it again after each search. Only
included sources are searched, and saved retrieval settings and blocked terms
apply. The RAG prompt templates are not used. A search query can have 1 to 4000
characters, so shorten the node's **Search query** if users send longer messages.

Run records, event streams, evaluations and approval requests can quote what was
found. They are visible only to people who may search every local index the design
or its nested flows use. Losing that access, or removing the index, hides them. You
can still cancel a run you can no longer read. Live text is checked before every piece
is sent, so an open stream ends as soon as access is lost or cannot be checked. An
evaluation starts only when every nested version can be read, because those versions
decide who may see its replies.

A published version that searches a local index runs in the designer but cannot be
deployed. Anyone allowed to call a deployed agent, or to read its traces, would see
passages without having the RAG permissions.

The designer runner must support text search. With an older `agent-runtime` the run
fails with `knowledge base not found` and returns no passages. Update the runner
first, then the gateway.

For the API, `GET /api/v1/knowledge-bases?for=agents` lists local indexes with
`"backend": "local"`. Put the opaque ID in the node's `knowledge_base` setting exactly
as listed. A resource ID with spaces around it is refused when you validate, run,
evaluate, publish or deploy. If an older design has one, choose the resource again and
save. If a published version has one, publish the design again. The same ID works in
`POST /api/v1/knowledge-bases/{id}/search`:

| Base | Body |
| --- | --- |
| `local` | `{"query": "When does the ferry depart?", "limit": 4}` |
| `qdrant` or `pgvector` | `{"vector": [0.1, 0.2], "limit": 4}` with the base's dimensions |

The wrong kind of body returns 422. The list without `for=agents` still holds only
vector bases, because its clients read `dimensions` and send vectors.

## Reproduce the local verification

Run from the platform repository with its pinned contracts checkout,
the Go module cache, Node and already installed frontend dependencies.
The test server uses a disposable store and an injected authenticated user.
No login, persistent keys, containers or paid services are needed.
Run each command after the previous one exits.

```sh
export GOPROXY=off GOTOOLCHAIN=local GOFLAGS=-p=1 GOMAXPROCS=1
go test -C go -race -buildvcs=false -count=1 ./internal/rag ./internal/policy ./internal/auth
(cd frontend && node_modules/.bin/tsc --noEmit --incremental false)
(cd frontend && node --import tsx --test --test-concurrency=1 tests/rags.test.tsx)
go test -C go -tags ragconsole -race -buildvcs=false -count=1 -parallel 1 -v ./internal/httpapi -run '^Test(RAG|FrontendRoutes|QdrantKnowledgeIs|KnowledgeConfiguration|KnowledgeBackend)'
```

Local results for the implementation based on platform c29886a

- `make lint` and `make test-go` passed with a single worker. All 31 Go
  packages containing tests passed with race detection enabled.
- TypeScript and all 223 frontend tests passed, including seven RAG UI
  tests. The separate vendor integrity test passed. A one-worker Next.js
  production build exported 39 static pages including `console/rags.html`
  in a disposable tree.
- All 12 focused gateway tests passed. The local rerun also compiled
  the optional `rageval` tag and explicitly excluded `TestRAGQuoteEval`.
  The synthetic retrieval evaluation scored 5/5 top-one and 2/2 no evidence.
- The gateway tests used a short HTTP write deadline and slow simulated
  model. Storage tests exercised concurrent create and delete, quota
  recovery and compact manifests. The storage test passed eight runs each
  with the file store and PostgreSQL 15.17 on a private Unix socket. Each
  run raced base removal against creation and two writers for the last
  quota slot. This exercises concurrent transactions in one gateway process.
  To repeat against a disposable PostgreSQL database, set `TEST_DATABASE_URL`
  and run `go test -C go -race ./internal/httpapi -run '^TestRAGStorageInvariants$' -count=8`.
  Each invocation creates test tenants and runs migrations. Never target
  an existing production database.

The React test in JSDOM sent HTTP requests to a real loopback Go gateway
and verified the default preview, edited templates, a cited departure
at 07:45, a blocked question, a replacement at 09:30, reindexing and
deletion. API tests also covered excluded sources, stale write conflicts,
failed replacements, empty evidence, access revocation, an unselected
base, separate in-memory stores and cross-project requests. The
authentication suite checks tenant claim mismatches separately.

The external embedding runner, Qdrant and model endpoints were simulated
with loopback HTTP fixtures. No real model inference, pgvector or Qdrant
service, live browser or deployment was tested.
The local path evaluates behavior on synthetic examples only. It does not
measure retrieval quality on your corpus.

## Repeatable evaluations

The default Go suite runs `TestRAGRetrievalEval` against four synthetic
documents. It requires the labelled document to rank first for all five
answerable questions and both unrelated questions to return no evidence.

Before enabling a model, after model or prompt changes and monthly while
in use, run the optional synthetic quote evaluation against an approved
test endpoint with the model settings above. This sends synthetic passages
and questions to that endpoint and can incur charges. It requires two
correctly cited answers and one abstention, including an instruction in
a passage that conflicts with the first answer. Review failures before
enabling the model. This check is excluded from default CI.

```sh
go test -C go -tags rageval -count=1 ./internal/httpapi -run '^TestRAGQuoteEval$'
```

# Image builds

Kionga builds container images in the cluster and pushes them to your
registry, for anything it runs: applications, functions, container agents and
pipeline steps. Nobody needs a container engine on their own computer.

Images need Kubernetes and a registry. On Compose, or while
`KIONGA_BUILD_REGISTRY` is not set, every endpoint below answers `409` with
`{"error":"not_configured","message":…,"steps":[…]}` and the console shows the
same steps. With the Helm chart, set `applications.registry.url` and
`applications.registry.pushSecretName`; applications themselves may stay off.

## Build an image

1. Open **Images** and choose **New image**.
2. Choose where the build comes from:
   - **Write a Dockerfile.** At most 64 KiB, with two examples to start from.
     There are no files to `COPY`; write short ones in the Dockerfile with a
     here-document, as the web service example does.
   - **From a Git repository.** An `https://` address without credentials or a
     query (`?`), and optionally a
     branch, tag or commit, a context directory and the path of the Dockerfile.
3. Choose **Build now**. The page shows the build's status, log and duration,
   and says in words why a build failed.
4. Use the address from **Latest image**. It ends in the image's digest, so
   what runs never changes when you build again. The image fields of
   applications, functions, container agents and pipeline container steps
   suggest the built images of the chosen project; any other address still
   works there.

Workloads never run as root, and Kubernetes checks that by number: end the
Dockerfile with a numeric user such as `USER 65534`.

The cluster's nodes pull the image like any other. A private registry needs an
image pull Secret in every namespace that runs it, the pipeline namespace
included.

### Build arguments

Build arguments fill `ARG` lines. They are stored and shown in plain text and
stay readable in the image's history. A value is one line. **They are not for
secrets.**

### Private repositories

An administrator creates a Secret in the workload namespace with an access
token that can read the repository:

```bash
kubectl -n kionga-workloads create secret generic github-read --from-file=token=./token
kubectl -n kionga-workloads label secret github-read kionga.dev/workload-secret=true
```

The file must hold the token alone, at least 8 characters and without a line
break at the end. Enter the
Secret's **name** in the image form. BuildKit gets the token as a file, and
offers it to the host of the repository only. For `github.com` that is every
repository the token can read, so give it read access to as few as possible. The token
is never part of a custom resource, a Job, a record or a message, and known
forms of it are removed from build logs.

Each build gets its own copy of the token, in an immutable Secret with the name
of its Job. A token that you replace is used by the next build; one that runs
keeps the token it started with. The copy is needed to find the token in the
log, so it stays for as long as the log does: until a day after the build ends,
or until it is cancelled. Without its copy a log is withheld. When a token has
leaked, revoke it at the Git host: replacing the Secret does not remove copies.

Anybody who may build images in a project can name any labelled workload
Secret, and a Dockerfile can do as it likes with what it reads. Label only
Secrets you would hand to those people, exactly as for `secret_refs` of an
application.

## API

| Route | Purpose |
| --- | --- |
| `GET /api/v1/images` | Images with their last build and latest address; `?project_id=` narrows the list |
| `POST /api/v1/images` | Record an image; starts no build |
| `GET`, `PUT`, `DELETE /api/v1/images/{id}` | Read, replace or delete an image |
| `GET /api/v1/images/{id}/builds` | The last 30 builds, newest first |
| `POST /api/v1/images/{id}/builds` | Start a build; `409 build_active` while one is unfinished |
| `GET /api/v1/images/{id}/builds/{build}` | One build |
| `POST /api/v1/images/{id}/builds/{build}/cancel` | Ask a build to stop; `409 build_finished` once it has a result |
| `GET /api/v1/images/{id}/builds/{build}/logs` | The end of its log; `?tail=` up to 2000 lines |

```json
{
  "project_id": "prj-1",
  "name": "trainer",
  "inline_dockerfile": "FROM python:3.12-slim\nRUN pip install scikit-learn\nUSER 65534\n",
  "build_args": [{"name": "PYTHON_VERSION", "value": "3.12"}]
}
```

A Git image has `source {git, ref, context_dir, dockerfile}` in place of
`inline_dockerfile`, and optionally `git_secret_ref`. A request that is not
valid answers `422` with the fields. An image's name and project never change.

A build is `pending`, `running`, `succeeded`, `failed` or `cancelled`. The last
three are final. A build that completes before a cancel reaches it keeps its
image. When it pushes in the very moment that it is stopped, the image can be
in the registry although the build says `cancelled`.

`DELETE` answers `409 image_in_use` while an application, function, agent,
model endpoint or pipeline definition runs the image, and names the ones you
may see. Images already pushed stay in the registry; remove them there.

Once a delete has begun, the image takes no new build (`409 image_deleting`). When
Kubernetes does not answer halfway, the image stays with `deleting` set. Delete it
again to finish. An image that somebody creates under the same name meanwhile is
another image: the older delete leaves it and its builds alone.

The gateway's records decide which builds may exist. Each time it lists the images
or starts a build, it removes `KiongaImageBuild` resources whose build is in no
record, for instance because Kubernetes did not answer when the image was deleted.

Reading needs the `images` service and access to the project. Creating,
building, cancelling and deleting also need the `images_write` permission, held
by the same roles as `applications_write`. A build may use 2 CPUs and 4 GiB of
memory, and a provisioned user's compute grant must cover that. Every one of
these changes is audited.

## How it runs

The gateway creates one `KiongaImageBuild` custom resource per build. Its spec
never changes. The operator turns it into the same rootless BuildKit Job that
builds applications and functions from source:

- It pushes to `<registry>/<namespace>.images.<project>.<name>:<build>`, which
  no application or function build can use, and reports the digest.
- An inline Dockerfile travels in a ConfigMap the build owns. Build arguments
  are single arguments of `buildctl`. Neither reaches a shell.
- `KIONGA_IMAGE_BUILD_CONCURRENCY` (default 2, at most 20) image builds run at
  once in the namespace, oldest first; the others wait and say so. Builds of
  applications and functions do not count and never wait for an image.
- The start is recorded before the Job exists. A build whose Job disappears
  before its result was read, or never appears, ends as failed with an unknown
  result. It is never started a second time.
- When a quota, a policy or too many requests keep Kubernetes from creating the
  Job, the build says so and tries again. Meanwhile it takes no slot, so other
  builds go ahead. An hour after the first refusal it ends as failed.
- A build has an hour. Kubernetes keeps its log for a day after it ends; a
  cancelled build's log goes at once.
- The annotation `kionga.dev/cancel-requested: "true"` cancels a build. The
  operator suspends its Job, waits until the container has stopped, for two
  minutes at most, stores how the build ended and then deletes the Job. The
  build says that it is stopping meanwhile, and keeps its slot.

Rootless BuildKit needs user namespaces. On Ubuntu 24.04 and later nodes that
means `kernel.apparmor_restrict_unprivileged_userns=0`. A Dockerfile is code:
its `RUN` lines run in the workload namespace with the network access of build
pods, so grant `images` as you would grant deploying an application.

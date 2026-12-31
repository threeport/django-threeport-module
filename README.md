# Django Threeport Module

A [Threeport](https://threeport.io) module that manages Django application
deployments.

Like every Threeport module, this is a Go project. Django is the workload the
module deploys, not the language it is written in: the controller reconciles
`DjangoDefinition` and `DjangoInstance` objects by generating Kubernetes
manifests and handing them to the Threeport API as a Kubernetes workload.

## Objects

**`DjangoDefinition`** describes how a Django application is built and
configured. It is the reusable part: one definition can back many instances.

| Field | Required | Notes |
|---|---|---|
| `Image` | yes | The application's container image. Unlike WordPress, Django has no canonical public image — every project builds its own — so the module cannot deploy anything without it. |
| `SettingsModule` | no | Passed to the app as `DJANGO_SETTINGS_MODULE`, e.g. `myapp.settings.production`. |
| `Environment` | no | Drives defaults such as replica count. Defaults to `dev`. |
| `Replicas` | no | Overrides the replica count derived from `Environment`. |
| `RunMigrations` | no | Runs `django-admin migrate` before the app is made available. Defaults to `true`, because Django requires it on any schema change. |
| `Env` | no | Extra literal environment variables as `KEY=VALUE` entries, applied to every instance. For non-sensitive config only: values end up in the workload manifest. See [Environment variables](#environment-variables). |
| `SecretEnvVars` | no | Extra environment variables read from an existing Kubernetes secret (`Name`, `SecretName`, `SecretKey`), applied to every instance. |

**`DjangoInstance`** is a running deployment of a definition.

| Field | Required | Notes |
|---|---|---|
| `SubDomain` | no | The subdomain used to reach this instance when a domain name is attached. Not yet acted on — see limitations. |
| `KubernetesRuntimeInstanceID` | no | The runtime to deploy to. Falls back to the control plane's default runtime when unset. |
| `DjangoDefinitionID` | yes | The definition this instance deploys. |
| `Env` | no | Literal environment variables for this instance only. A name also set on the definition overrides it. Non-sensitive config only. |
| `SecretEnvVars` | no | Secret-referenced environment variables for this instance only. Overrides same-named definition variables. |

### Environment variables

Both objects accept `Env` (literal `KEY=VALUE` entries) and `SecretEnvVars`
(references to a key in a Kubernetes secret). They reach the application
container and the migration job.

Definition-level variables are baked into the shared manifest, so every
instance gets them. Instance-level variables are rendered as a Kustomize
strategic merge patch on the instance's workload, so they add to the
definition's and, when a name is set on both, the instance's value wins
regardless of whether either side used a literal or a secret reference. Other
instances of the same definition are unaffected.

```yaml
# samples/django-definition.yaml
DjangoDefinition:
  Name: myapp
  Env:
    - FEATURE_X=off
    - DB_HOST=myapp-postgres        # host and port are not secret
    - DB_PORT=5432
  SecretEnvVars:
    # the password the module generates for the database
    - Name: DB_PASSWORD
      SecretName: myapp-db
      SecretKey: POSTGRES_PASSWORD

# samples/django-instance.yaml
DjangoInstance:
  Name: myapp-prod
  DjangoDefinition:
    Name: myapp
  Env:
    - FEATURE_X=on                  # overrides the definition's value
  SecretEnvVars:
    # a secret you created in the target namespace beforehand
    - Name: POSTMARK_API_KEY
      SecretName: myapp-prod-postmark
      SecretKey: api-key
```

**Put credentials in `SecretEnvVars`, not `Env`.** `Env` values are encrypted in
the Django object's own database column and redacted by `get`, but they are
decrypted to build the workload: a definition's `Env` is written into the
workload definition's manifest, and an instance's into the workload instance's
Kustomize overlay. Threeport stores both unencrypted, and Kubernetes shows
literal env values in the pod spec. `Env` is for non-sensitive settings such as
feature flags and hostnames. `SecretEnvVars` only references a secret by name
and key, so no value passes through Threeport at all.

`DATABASE_URL`, `SECRET_KEY`, `DJANGO_SETTINGS_MODULE` and `PYTHONPATH` are set
by the module and cannot be overridden. A name may appear once per object,
in either `Env` or `SecretEnvVars`. The API enforces these rules itself and
answers 400 to a request that breaks them, so they hold for direct API callers
as well as for `tptctl`. `tptctl ... get` redacts `Env` values
unless `--decrypt-secrets` is passed. Environment variables are applied when
the object is created: a replace that changes them is rejected (see limitations).

## Status

What works today, updated as the module progresses.

| Piece | State |
|---|---|
| SDK config and API objects | done |
| Generated API server, client, controller scaffolding | done |
| Kubernetes manifests for the Django app | done |
| Definition reconciler | done |
| Instance reconciler | done |
| Config abstractions (`pkg/config`) | done — see `samples/` |
| tptctl plugin | builds, installs, and serves its subcommands |
| Verified against a live control plane | yes — see below |
| Demo application and deploy example | `examples/` |

## What has been verified

The module was installed into a Threeport control plane on kind and exercised
end to end with a minimal Django image:

- creating a `DjangoDefinition` produces a `KubernetesWorkloadDefinition`
- creating a `DjangoInstance` before its definition finished reconciling
  requeues and succeeds on the retry, rather than failing
- the workload deploys six resources: the database volume claim, a PostgreSQL
  deployment and service, the migration job, and the application deployment and
  service. The two Secrets are not part of the manifest: the instance reconciler
  creates them in the instance's namespace
- the migration job completes on its first attempt
- the application starts, stays ready, and reaches its database: the demo
  image's health endpoint answers `{"status": "ok", "database": "reachable"}`
- deleting the instance removes the workload, and the API refuses to delete a
  definition that still has instances
- deleting the definition removes the workload definition

Four things came out of those runs and are now fixed.

**The migration job could not import the project.** It failed with
`ModuleNotFoundError` while the application started fine. `django-admin` is an
installed console script, so Python puts its own directory on `sys.path` and
not the project's; a server such as gunicorn adds the working directory itself,
which is why only the job broke. The job now sets `PYTHONPATH=.`, which assumes
the image keeps its project at the working directory — the usual layout.

**The migration job raced the database.** Started alongside PostgreSQL, its
first attempt failed with `connection refused` and only the retry succeeded.
That left migrations one slow database start from failing outright, since
`backoffLimit` is 1. The job now waits on an init container running `pg_isready`
rather than leaning on the retry, which also keeps a genuine migration failure
from being retried against a healthy database.

**Namespaces were declared and ignored.** The manifests set
`namespace: default` on every object, and Threeport assigned its own namespace
per workload instance regardless. The declarations were removed rather than
left to imply a control the module does not have.

**Credentials were shared by every instance of a definition.** The database
password was minted inside `djangoYaml`, which renders once per definition, so
every instance backed by it received the same one. Both credentials are now
generated by the instance reconciler and written into the instance's own
namespace. Threeport names that namespace while it reconciles, so the reconciler
requeues until it can read it back off the workload resources; pods wait in
`CreateContainerConfigError` until the Secrets appear and then start unattended.

### A note on verifying fixes here

The first attempt at the `PYTHONPATH` fix passed its unit test and was not
running: the images are rebuilt under the same `v0.0.1-dev` tag, so the kubelet
kept serving the cached one and the controller went on emitting the old
manifest. Changes to manifest generation are only proven by redeploying and
reading the resulting object, not by the test suite. Set the controller's
`imagePullPolicy` to `Always`, or install with `--debug`, before concluding a
change took effect.

## Known limitations

**No managed database.** The database is always a containerized Postgres
deployed alongside the application. The WordPress module offers a
`ManagedDatabase` flag that delegates to an `AwsRelationalDatabaseDefinition`,
but that object does not exist in the Threeport `0.7` line — the only AWS
objects there are `AwsProvider`, `AwsEksKubernetesRuntimeDefinition` and
`AwsEksKubernetesRuntimeInstance`. The field was left out rather than accepted
and ignored. It can be added once Threeport offers a managed database object
again.

**Credentials are plain Kubernetes Secrets, not Threeport `Secret` objects.**
The database password and `SECRET_KEY` are generated by the instance reconciler
and written straight into the instance's namespace as `<definition>-db` and
`<definition>-app`. A Threeport `Secret` would pull in `external-secrets` and a
cloud secret manager as a live dependency, which is a larger commitment than
this module needs. The `DjangoInstance` API does not expose either credential,
so the storage can be swapped later without an API change.

**There is no rotation path.** The reconciler creates a Secret if one is absent
and never rewrites an existing one, because rewriting would hand Postgres a
password it no longer accepts and invalidate every session signed with the
previous `SECRET_KEY`. Rotating either value means deleting the Secret and
restarting the workload by hand.

**A replace updates the API object but not the running workload.** Both update
reconcilers are unimplemented stubs, so `tptctl django replace django-definition`
changes the stored definition and reports success while the deployment goes on
running what the previous definition rendered: a definition replaced from `dev`
to `prod` reads as `prod` in `get` and still runs one replica labelled `dev`.
Until the update reconcilers are written, changing a deployed application means
deleting and recreating it. Filling in the config abstractions is what made this
path reachable - before that a config file could not express the fields at all.

**Environment variables cannot be changed after creation.** Definition
variables are rendered into the workload definition once, and an instance's are
set as the workload instance's Kustomize overlay, which Threeport treats as
immutable. `replace` rejects any change to `Env`, values included, or to
`SecretEnvVars`, rather than storing an edit that would never be applied. To
compare literal values, `tptctl django replace` reads the control plane's
encryption key from your threeport config and decrypts the stored `Env`; a value
shown as `[encrypted value redacted]` in `get` output counts as unchanged.
Create a new definition or instance to change them.

**`SubDomain` is stored but not acted on.** Reaching an instance by subdomain
needs a gateway and a domain name attached to it, which is a second set of
Threeport objects this module does not create yet. The field is modelled so the
API does not have to change when it is implemented.

**`ALLOWED_HOSTS` is derived,** not configured, from the domain name and
subdomain attached to an instance.

## Threeport version

The Threeport version this module is built against is the
`github.com/threeport/threeport` version in [go.mod](go.mod), and its generated
code comes from the matching `threeport-sdk`.

Install onto a control plane that runs the same Threeport version. The module API
uses tables and columns that the control plane's own database migrations create,
and the installer copies secrets from the control plane it is installing into,
including the message broker's `nats-ca-cert`.

## Trying it out

`examples/django-demo` is a minimal Django application built for this: it
serves a health endpoint that queries the database, so a successful response
proves the application started, found its settings, and reached PostgreSQL.

It is deliberately small — two installed apps, no static files, no admin — so a
failure points at the module rather than at the application.

### 1. Build and publish the demo image

The dev flow pulls from the local registry that `mage dev:localRegistryUp`
starts on port 5001, not from `ImageNamespace`.

```bash
cd examples/django-demo
docker build -t localhost:5001/django-demo:v0.1.0 .
docker push localhost:5001/django-demo:v0.1.0
```

### 2. Build and install the module

```bash
mage build:allImagesDev     # api, database migrator, controller
mage install:plugin         # puts the tptctl plugin in ~/.threeport/plugins
tptctl django install -r localhost:5001
```

`-r localhost:5001` matters: the install defaults to `ImageNamespace`, and the
dev images are in the local registry.

The install goes into the control plane your current `tptctl` context is
connected to, in whatever Kubernetes namespace that control plane runs. To use
another control plane from your Threeport config, name it with
`-i/--control-plane-name`, which means the same on every `tptctl django` command.

#### Installing on a child control plane

A child control plane is installed through its parent. Connect to the parent and
name the child:

```bash
tptctl django install --child-control-plane-name my-child
```

The command records the install on the parent, and the parent's controller runs
it against the child, so it returns as soon as the install has started rather
than when the module is running. Without `--child-control-plane-name` the module
is installed on the control plane you are connected to.

`--control-plane-name` used to name the child on this command. It now chooses the
control plane to connect to, so update any script that installs on a child.

The parent hands the child only the image namespace, image tag and module
namespace. `--debug` and `--image-pull-secret-file` have no effect together with
`--child-control-plane-name`, and the command does not warn about it. For a child
that pulls from a private registry, install directly while connected to the child.

#### Module namespace

`--module-namespace` installs the module into a Kubernetes namespace other than
the default, `threeport-django`. The control plane passes it to this plugin
itself when a module is not in its default namespace.

### 3. Deploy an application

```bash
tptctl django create django -c samples/django.yaml
```

`samples/django.yaml` creates a definition and an instance that share a name -
a defined instance. `samples/django-definition.yaml` and
`samples/django-instance.yaml` create either half on its own, which is what to
use for several instances of one definition.

A config file is read strictly: a field the values objects do not carry is an
error rather than something quietly ignored. `Image` is required, `Name` and
`Environment` have to be usable as Kubernetes label values, and `Replicas`
cannot be negative - all of them reported before anything is sent to the API.

A replace keeps an instance on the runtime it is already on. Omitting
`KubernetesRuntimeInstance` means "the default" on a create and "leave it where
it is" on a replace, so editing an unrelated field in a config that does not
name a runtime cannot move a running workload to another cluster. Naming a
different one is reported rather than performed.

`examples/deploy` does the same thing through the client library. It predates
the config abstractions and is kept because it is a compact example of driving
the module from Go.

Watch it arrive. Threeport assigns a namespace per workload instance, so find
it rather than assuming `default`:

```bash
NS=$(kubectl get ns -o name | grep myapp- | sed 's|namespace/||')
kubectl -n $NS get pods
```

Expect three: PostgreSQL running, the migration job `Completed`, and the
application running. Then reach the application:

```bash
kubectl -n $NS port-forward svc/myapp 8080:80
curl localhost:8080
# {"status": "ok", "database": "reachable"}
```

### 4. Clean up

```bash
tptctl django delete django -c samples/django.yaml
```

Deletion is asynchronous: the API marks the instance and the reconciler tears
the workload down before the row goes away. `DjangoInstanceConfig.Delete` waits
for that, so removing a defined instance no longer fails on the definition
still having instances attached.

`examples/deploy` has no such wait, so `go run ./examples/deploy -name myapp
-delete` can still report that instances exist. Run it again after a few
seconds.

### 5. Uninstall the module

```bash
tptctl django uninstall
```

This removes the module's API and controller, its database tables, its Kubernetes
namespace and its registration with the control plane. Add `--keep-data` to leave
the tables in place for a later install.

The uninstall is refused while any `DjangoDefinition` or `DjangoInstance` exists,
including one still being deleted. Delete them first and wait until they are gone.
If the uninstall is interrupted, run the same command again to finish it. The
module can't be installed again until it has finished.

To uninstall from a child control plane, connect to the child itself with
`--control-plane-name`. It can't be done through the parent.

An installed module that was built before this command existed has to be updated,
by installing the current version over it, before it is uninstalled.

## Development

```bash
mage install:threeportSdk                    # install the SDK that go.mod pins
threeport-sdk gen --config sdk-config.yaml   # regenerate after changing pkg/api
go build ./...
mage build:plugin                            # build the tptctl plugin
```

`threeport-sdk` must match the `github.com/threeport/threeport` version in
`go.mod`. Run `mage install:threeportSdk` again whenever that version changes. It
replaces the `threeport-sdk` in your Go `bin` directory. If mage doesn't compile
after a version change, see [If Mage Does Not
Compile](https://github.com/threeport/threeport/blob/0.8/docs/docs/sdk/install.md#if-mage-does-not-compile).

Files ending in `_gen.go` are regenerated every time, so don't edit them. On every
pull request, the [Threeport SDK Check](.github/workflows/threeport-sdk-check.yml)
workflow fails if generated code is out of date, then builds and tests the module.
To check for drift locally:

```bash
threeport-sdk gen --check --config sdk-config.yaml
```

`go build ./...` reports an error for `magefiles` (mage supplies its own `main`);
use `mage -l` to check that package compiles.

To cut a release, see [docs/release.md](docs/release.md).

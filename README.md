# activehours

A Kubernetes operator that decides when an application is allowed to run.

You describe the hours an application should be active. Outside those hours the
operator scales its Deployment to zero, and inside them it brings the Deployment
back to its previous size. An optional external on/off switch can override the
schedule at any time.

Typical use: turning off development and test environments at night and on
weekends, with a way to switch one back on when somebody needs it.

> **Status:** early prototype (`v1alpha1`). Fields may change.

## How it decides

For each `ActiveHours` object, the operator answers one question: *should this
application be running right now?*

1. **The schedule** says yes inside a window and no outside every window.
2. **The override** (optional) is an external switch that can say `on`, `off`
   or `auto`.

| Override says | Result |
|---|---|
| `on` | Run, whatever the schedule says |
| `off` | Scale to zero, whatever the schedule says |
| `auto`, or no override configured | The schedule decides |

If the answer is "no", the operator saves the Deployment's current replica
count and scales it to zero. If the answer is "yes", it restores the saved
count.

## Example

```yaml
apiVersion: scheduling.activehours.dev/v1alpha1
kind: ActiveHours
metadata:
  name: web-hours
spec:
  targetRef:
    name: web                # a Deployment in the same namespace
  timezone: Asia/Kolkata     # optional, defaults to UTC
  schedule:
    - days: [Mon, Tue, Wed, Thu, Fri]
      start: "09:00"
      end: "19:00"
  override:                  # optional
    type: http
    pollInterval: 60s
    http:
      url: https://example.com/switch/dev
      authSecretRef:
        name: switch-token
```

```console
$ kubectl get activehours
NAME        TARGET   STATE      DECIDED BY   OVERRIDE   NEXT CHANGE            READY
web-hours   web      Inactive   Schedule     auto       2026-11-30T03:30:00Z   True
```

## Fields

### `spec`

| Field | Required | Meaning |
|---|---|---|
| `targetRef.name` | yes | Name of the Deployment to control. It must be in the same namespace as the `ActiveHours` object. |
| `timezone` | no | Timezone used to read the schedule, as an IANA name such as `Europe/London`. Defaults to `UTC`. |
| `schedule` | see note | List of windows during which the application should run. |
| `override` | see note | External switch that takes priority over the schedule. |

At least one of `schedule` or `override` is required. With an override and no
schedule, the application runs only while the switch says `on`.

### `spec.schedule[]`

| Field | Meaning |
|---|---|
| `days` | Days on which the window starts: `Mon`, `Tue`, `Wed`, `Thu`, `Fri`, `Sat`, `Sun`. |
| `start` | Opening time, 24-hour `HH:MM`. |
| `end` | Closing time, 24-hour `HH:MM`. |

If `end` is the same as or earlier than `start`, the window closes on the
following day:

- `start: "22:00"`, `end: "06:00"` is a night shift.
- `start: "00:00"`, `end: "00:00"` is the whole day.

Windows may overlap or touch; they are treated as one continuous stretch.

### `spec.override`

| Field | Required | Meaning |
|---|---|---|
| `type` | yes | Where the switch is read from. Currently only `http`. |
| `pollInterval` | no | How often the switch is read, such as `30s` or `5m`. Defaults to `60s`; the minimum is `5s`. |
| `http.url` | yes, for `http` | Address the operator sends a `GET` request to. Must start with `http://` or `https://`. |
| `http.authSecretRef.name` | no | Secret in the same namespace that holds a token. |
| `http.authSecretRef.key` | no | Key inside that Secret. Defaults to `token`. |

## The HTTP switch

The operator sends a `GET` request to the URL and expects:

- status code `200`
- a plain-text body containing exactly one of `on`, `off` or `auto`

Upper or lower case and surrounding whitespace are ignored. Anything else,
including JSON, a different status code, or no answer within 10 seconds, counts
as a failed read.

```console
$ curl https://example.com/switch/dev
off
```

If `authSecretRef` is set, the request carries the header
`Authorization: Bearer <token>`:

```sh
kubectl create secret generic switch-token --from-literal=token=<your-token>
```

**When a read fails**, the last value that was read successfully stays in
force, so a network problem never switches an application on or off. If the
switch has never answered, the schedule decides. The failure is reported in the
object's status (see below).

Several `ActiveHours` objects may point at the same URL. That gives you one
switch for a whole environment.

The switch is polled, not pushed, so a change takes up to one `pollInterval`
to take effect.

## Status

```sh
kubectl get activehours web-hours -o yaml
```

| Field | Meaning |
|---|---|
| `status.state` | `Active` if the application should be running, `Inactive` if it should be at zero. |
| `status.decidedBy` | `Schedule` or `Override`: which input produced the current state. |
| `status.override.value` | The last value read successfully from the switch. |
| `status.override.lastCheckTime` | When the switch was last read, whether or not it worked. |
| `status.nextTransitionTime` | When the schedule next opens or closes a window, in UTC. An override can hold the state past this time. |

Two conditions report problems:

| Condition | `False` means |
|---|---|
| `Ready` | The desired state could not be applied. Reason `TargetNotFound`: the Deployment does not exist. Reason `InvalidSchedule`: the timezone name is not recognised. |
| `OverrideReachable` | The last read of the switch failed. The message says why. |

## Behaviour worth knowing

- **The operator only restores what it scaled down.** The saved replica count
  lives in the annotation `scheduling.activehours.dev/original-replicas` on the
  Deployment. A Deployment that was already at zero, without that annotation,
  is left alone even during active hours.
- **Scaling up by hand during inactive hours is undone.** The operator scales
  the Deployment back to zero straight away and remembers the new count. To run
  an application outside its hours, use the override or edit the schedule.
- **Scaling by hand during active hours is respected.**

## Known limits

- **Deleting an `ActiveHours` object does not restore the Deployment.** If the
  application is at zero when you delete the object, it stays at zero. Scale it
  back yourself with `kubectl scale deployment <name> --replicas=<n>`.
- **Only Deployments are supported.**
- **One `ActiveHours` object per Deployment.** Two objects targeting the same
  Deployment will fight each other.
- **Not compatible with a HorizontalPodAutoscaler** on the same Deployment, or
  with a GitOps tool (such as Argo CD) that enforces the replica count. Both
  will fight the operator.
- **The switch URL must be reachable from the operator**, not from your laptop.
- **Trust.** Anyone who may create `ActiveHours` objects in a namespace can
  make the operator send `GET` requests to any address it can reach, and can
  have a token from a Secret in that namespace sent to that address. Grant
  that permission accordingly.

## Try it locally

You need Go 1.26+, Docker, `kubectl` and [Kind](https://kind.sigs.k8s.io/).
This runs the operator on your machine against a throwaway cluster.

```sh
# 1. Create a throwaway cluster. This also points kubectl at it.
kind create cluster --name activehours-test

# 2. Teach the cluster about the ActiveHours object.
make install

# 3. Create something to control, and an ActiveHours object for it.
kubectl create deployment web --image=nginx:alpine --replicas=2
kubectl apply -k config/samples/

# 4. Run the operator. It keeps running until you press Ctrl+C.
make run
```

In a second terminal, watch what it does:

```sh
kubectl get activehours
kubectl get deployment web
```

Edit the times in `config/samples/scheduling_v1alpha1_activehours.yaml`, apply
it again, and watch the Deployment follow. When you are done:

```sh
kind delete cluster --name activehours-test
```

## Deploy to a cluster

**Build and push the operator image:**

```sh
make docker-build docker-push IMG=<some-registry>/activehours:tag
```

**Install the `ActiveHours` object type and deploy the operator:**

```sh
make install
make deploy IMG=<some-registry>/activehours:tag
```

The operator runs in the `activehours-system` namespace. If you see permission
errors, you may need cluster-admin rights to install it.

**Uninstall:**

```sh
kubectl delete activehours --all --all-namespaces
make undeploy
make uninstall
```

Remember that deleting `ActiveHours` objects does not scale applications back
up (see [Known limits](#known-limits)).

### Distributing it

To produce a single YAML file that others can install with `kubectl apply -f`:

```sh
make build-installer IMG=<some-registry>/activehours:tag
```

This writes `dist/install.yaml`. A Helm chart can be generated with
`kubebuilder edit --plugins=helm/v2-alpha`.

## Development

| Path | What it holds |
|---|---|
| `api/v1alpha1/activehours_types.go` | The fields of the `ActiveHours` object. |
| `internal/schedule/` | Schedule logic: "is now inside a window, and when does that change?" No Kubernetes code. |
| `internal/source/` | Reading the external switch. One file per kind of switch. |
| `internal/controller/` | The controller: asks the schedule and the switch, then scales the Deployment. |
| `config/` | Generated manifests, permissions and samples. |

```sh
make manifests generate   # after changing activehours_types.go or +kubebuilder markers
make test                 # unit tests (downloads a local test API server on first run)
make lint                 # code style checks
```

Do not edit `config/crd/bases/`, `config/rbac/role.yaml` or `zz_generated.*`
files by hand; `make manifests generate` rewrites them.

If `make lint` fails with "could not load export data", your installed Go is
newer than the pinned linter supports. Run the linter with the Go version the
project declares instead:

```sh
GOTOOLCHAIN=go1.26.0 bin/golangci-lint run
```

### Adding another kind of switch

The controller only talks to the `Source` interface in
`internal/source/source.go`, so a new kind of switch does not change the
decision logic.

1. Add a file in `internal/source/` with a type that has a `Fetch` method
   returning `on`, `off` or `auto`.
2. In `api/v1alpha1/activehours_types.go`, add the new name to the
   `OverrideType` enum and a settings block for it next to `http`.
3. In `internal/controller/activehours_controller.go`, add a `case` for it in
   `buildSource`.
4. Run `make manifests generate` and add tests.

Run `make help` to list every `make` target. More background is in the
[Kubebuilder documentation](https://book.kubebuilder.io/introduction.html).

## License

Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

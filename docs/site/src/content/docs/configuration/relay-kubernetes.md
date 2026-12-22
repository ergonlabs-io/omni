---
title: Relay on Kubernetes
summary: Deploy omni-relay with Helm, persistent storage and a TLS certificate you manage.
last_updated: 2026-12-22
related:
  - ../configuration/self-hosted-relay/
  - ../configuration/configuration-file/
---

# Relay on Kubernetes

:::caution[Experimental]
The relay ships with 1.0 as an experiment, and may change or be removed. Pairing
devices is experimental too: its commands run only with `OMNI_EXPERIMENTAL=1` set.
:::

The chart in `deploy/helm/omni-relay` runs one relay with persistent storage. See
[Self-hosted relay](../self-hosted-relay/) for what it keeps, its limits, and how to
connect your devices.

## Before you start

You need a Kubernetes cluster (1.23 or later), Helm 3, `kubectl`, a DNS name, and a
TLS certificate your devices trust. The cluster needs a storage class that can
provision a writable volume, or an existing claim in the relay's namespace. Its
volume must support Unix ownership and permissions, and `fsGroup`, or already
allow user 65532 to create directories at its root.

Check out omni at the release you want to run: the chart comes from the checkout, and
from 1.0 on the image is published as `ghcr.io/ergonlabs-io/omni-relay`, tagged with
the release's version without the `v`. Create the namespace:

```sh
kubectl create namespace omni-relay
```

To run an image you built instead, push it to a registry your cluster can reach, and
use that registry and tag in the values below:

```sh
make relay-image VERSION=relay-1
docker tag omni-relay:relay-1 registry.example.com/omni-relay:relay-1
docker push registry.example.com/omni-relay:relay-1
```

Have your certificate manager create a TLS Secret named `relay-tls` in that
namespace, with keys `tls.crt` (the certificate chain) and `tls.key` (the private
key). The chart only mounts an existing Secret; keep private keys out of values
files. Devices prove their identity with device keys, so there is no shared relay
password or token to configure.

## Install

Save this as `relay-values.yaml`:

```yaml
image:
  repository: ghcr.io/ergonlabs-io/omni-relay
  tag: 1.0.0
origin: wss://relay.example.com
tls:
  existingSecret: relay-tls
service:
  type: LoadBalancer
persistence:
  size: 8Gi
```

Then install from the repository root:

```sh
helm install omni-relay deploy/helm/omni-relay \
  --namespace omni-relay -f relay-values.yaml --wait --timeout 5m
kubectl -n omni-relay get service omni-relay-relay
```

Point DNS at the load balancer. It must forward TCP port 443 to the Service
without terminating TLS; the relay listens on 8443 inside the pod. If your
provider needs annotations for a TCP load balancer, set `service.annotations`.
Check that `https://relay.example.com/healthz` answers `ok`. The pod's startup,
readiness and liveness probes use that same endpoint over HTTPS.

Set each device's relay URL to the exact `origin` value. Include the external port
if it isn't 443. Leave paths out of the public URL: devices connect at `/v1/relay`.

## Values that matter

- **`image.repository`, `image.tag`** name the image to run. Use a fixed tag for
  each upgrade. `imagePullSecrets` takes a list such as `[{name: registry-auth}]`
  naming existing registry Secrets in the namespace.
- **`origin`** is the public `wss://` URL your devices sign when they connect. Keep
  it stable across upgrades.
- **`tls.existingSecret`** names the relay's certificate Secret.
- **`persistence.storageClass`** selects a storage class. The default uses the
  cluster's default class; `""` requests no class. `persistence.existingClaim`
  reuses a claim instead of creating one.
- **`relay.clientIPHeader`** and **`relay.trustedProxies`** tell the relay each
  client's address behind an Ingress. See [TLS and Ingress](#tls-and-ingress).
- **`service.externalTrafficPolicy`** set to `Local` keeps each client's address on
  a `LoadBalancer` or `NodePort` Service. With the Kubernetes default, `Cluster`,
  clients can look like cluster nodes and share their limits.
- **`relay.maxConnectionsPerSource`** caps the connections from one network
  address, 16 by default, so that a few addresses can't hold all 1,000. Raise it if
  many of your devices share one address, as in an office.
- **`relay.retention`**, **`relay.maxStoreBytes`** and **`relay.maxConnections`**
  bound stored messages and connections. Defaults are seven days, 4 GiB and 1,000
  connections. Leave space above the byte limit for file and allow-list overhead.
  `relay.extraArgs` takes additional nonsecret command-line flags, such as
  `["-rate-per-second=10", "-rate-burst=50"]`; don't override the chart's listen,
  data directory or TLS flags.
- **`resources`** sets CPU and memory requests and limits. Defaults request 100m
  CPU and 128 MiB memory, with limits of one CPU and 512 MiB. Watch usage and
  adjust for your traffic and queue size.

The relay runs as user 65532, with a read-only root filesystem and no service
account token. It creates a private `queue/` directory inside the volume for its
store. An existing store there must belong to 65532 with directories at `0700`
and files at `0600`. The pod uses `fsGroupChangePolicy: OnRootMismatch` so mounting
an initialized volume doesn't make private directories group-readable again.
Storage drivers that change permissions themselves must preserve those modes.

## TLS and Ingress

TLS stays enabled in the relay. Plain WebSocket mode binds only to loopback and
can't receive traffic from a Kubernetes Service.

An optional Ingress routes `/` without rewriting paths. Your controller must
support WebSockets and either HTTPS upstreams or TLS passthrough. For example,
an ingress-nginx controller configured for HTTPS upstreams can use:

```yaml
ingress:
  enabled: true
  className: nginx
  host: relay.example.com
  tlsSecretName: relay-tls
  annotations:
    nginx.ingress.kubernetes.io/backend-protocol: HTTPS
    nginx.ingress.kubernetes.io/proxy-read-timeout: "3600"
    nginx.ingress.kubernetes.io/proxy-send-timeout: "3600"
```

Keep `service.type: ClusterIP` when using an Ingress. The controller's TLS and
upstream certificate verification settings are controller-specific; configure
trust for the relay's certificate if upstream verification is enabled. With
passthrough, the relay presents its certificate directly to devices.

Behind an Ingress, every connection comes from the controller's pod. The relay limits
what each network address may do (see
[Limits per address and per device](../self-hosted-relay/#limits-per-address-and-per-device)),
so it has to know each client's own address. Otherwise all your devices share one
address's limits, and one person could use them up. With `ingress.enabled`, the
chart won't render until you set one of these:

```yaml
relay:
  clientIPHeader: X-Forwarded-For
  # The ingress controller's pod addresses, and no others.
  trustedProxies: ["10.42.3.0/24"]
```

The relay believes that header only from `trustedProxies`, and ignores it from
anyone else. List only the controller's pod addresses, such as a range its pods
are pinned to, never the whole pod CIDR: any other pod, and traffic that a
`NodePort` or `LoadBalancer` Service translates, can come from there and would
name its own address. So the chart takes `relay.clientIPHeader` only with
`service.type: ClusterIP`. Check your controller's settings: it must add the
client's address to `X-Forwarded-For` or replace the header, never pass a client's
own header on unchanged.

With TLS passthrough the controller can't add a header. Then either set
`ingress.sharedSource: true`, accepting that every client shares one address's
limits, and raise the `-max-*-per-source` limits in `relay.extraArgs` to suit; or skip
the Ingress and use a `LoadBalancer` Service with `externalTrafficPolicy: Local`.
Never set `relay.clientIPHeader` with passthrough: the header would be the client's
own.

## Upgrade and keep the store

Back up the volume before upgrading; stop the relay while taking a file copy.
Update the image tag in your values file, then run:

```sh
helm upgrade omni-relay deploy/helm/omni-relay \
  --namespace omni-relay -f relay-values.yaml --wait --timeout 5m
```

The Deployment uses one replica and a `Recreate` strategy. Upgrades briefly
disconnect devices, which reconnect by themselves; queued messages survive.
Pairing mailboxes live in memory, so restart any pairing still in progress.
Don't scale the Deployment or share its store with another relay process.

The relay reads its TLS certificate at startup. After your certificate manager
rotates the Secret, restart the Deployment to pick it up:

```sh
kubectl -n omni-relay rollout restart deployment/omni-relay-relay
kubectl -n omni-relay rollout status deployment/omni-relay-relay
```

A chart-created PVC is retained on `helm uninstall`. To reinstall with that
store, set `persistence.existingClaim` to its name (`omni-relay-relay` in these
examples). Delete the claim yourself only when you mean to discard the store.

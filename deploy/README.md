# phebs on Kubernetes

A community-maintained, single-replica deployment of
[phebs](https://github.com/bmeddeb/phebs) (self-hosted code search and static
change-impact analysis in one Go binary) on Kubernetes. Upstream deliberately
ships no official image or manifests until the multi-replica P6 fleet profile,
so this is a working recipe for running today's single-replica phebs on a
cluster you control — not an official image, and not a scale or support
commitment.

The kit was verified on a 3-node linux/amd64 cluster (containerd, Kubernetes
1.35): image build from the v0.3.5 release artifacts, first-run setup,
indexing, and search all checked with `verify.sh`. The 2026-12-10 follow-up
changes (optional Secret, ClusterIP and secure cookies by default, the image
named once in kustomize) and the 2026-12-12 move to v0.3.28, which drops the
stale-runtime-file cleanup, were checked statically but have not been re-run
on a cluster. The v0.3.30 example below uses the published package
checksum. Its manifests were checked locally, without a cluster rollout.

## Layout

```
Dockerfile           two-stage build: download + SHA256-verify the official
                     release tarball, add git and a pinned SurrealDB
k8s/00-namespace.yaml
k8s/10-configmap.yaml    phebs runtime config (edit the connections list)
k8s/20-pvc.yaml          20Gi local-path claim (data on node-local disk)
k8s/30-deployment.yaml   single replica + Recreate + config-copy init container
k8s/40-service.yaml      ClusterIP (port-forward or your ingress)
k8s/kustomization.yaml   names the image once (registry and tag)
verify.sh            in-cluster health/login/version/index/search checks
```

## Build and push the image

The image is linux/amd64 only (the official releases publish only that
architecture) and self-contained: it downloads both release artifacts, checks
their SHA256 checksums, and needs no build context. Pass the release and its
checksum; the build refuses to run without them.

```bash
v=0.3.30
# The phebs-v$v-linux-amd64.tar.gz line of SHA256SUMS on the release page:
sha=c120eb6fcf281b589bb02b35150270ab65e7abb5aa4f3ca3eaf7de43e347b355
docker build --platform linux/amd64 \
  --build-arg PHEBS_VERSION=$v --build-arg PHEBS_SHA256=$sha \
  -t your-registry.example.com/phebs:$v .
docker push your-registry.example.com/phebs:$v
```

Then set `newName` and `newTag` in `k8s/kustomization.yaml` to the image you
pushed. That is the only place the image is named.

## Install

```bash
kubectl apply -k k8s/
```

The `phebs-git-auth` Secret is optional; create it only for private HTTP(S)
Git servers (see Day-2 operations).

On first start phebs prints a one-time setup token in the logs; open the UI,
paste the token, and create your admin account:

```bash
kubectl -n phebs logs deploy/phebs -c phebs | grep 'setup token'
```

The token is single-use and regenerated on every Pod restart; the log line
disappears once an admin exists. There is no password recovery — either keep
using an API key created in Settings, or back up and do a full reset below.

## Access

**Port-forward (as shipped)**: the Service is cluster-internal and session
cookies carry the Secure flag, which browsers accept over `http://127.0.0.1`:

```bash
kubectl -n phebs port-forward svc/phebs 3070:80   # http://127.0.0.1:3070
```

**TLS ingress**: route your ingress to Service `phebs` port 80, and list the
ingress controller's pod CIDR in `auth.trusted_proxies` so login rate limits
count real client IPs.

**Plaintext NodePort (opt-in, trusted networks only)**: in
`k8s/40-service.yaml` set `type: NodePort` and add `nodePort: 30700` under the
port (range 30000-32767), add `cookie_secure: false` under `auth:` in the
ConfigMap, then `kubectl apply -k k8s/` and restart. Session cookies and API
keys then cross the network in cleartext.

## Day-2 operations

```bash
# Logs / status
kubectl -n phebs logs deploy/phebs -c phebs --tail=50
kubectl -n phebs get pod -o wide

# Configuration changes (ConfigMap changes need a restart to take effect;
# kubectl apply -k overwrites in-cluster edits, so edit k8s/10-configmap.yaml
# if you re-apply the kit)
kubectl -n phebs edit configmap phebs-config
kubectl -n phebs rollout restart deploy/phebs

# Add/remove repositories: edit the connections list in the ConfigMap and
# restart. Credentials for HTTP(S) Git servers live in Secret phebs-git-auth:
kubectl -n phebs delete secret phebs-git-auth
kubectl -n phebs create secret generic phebs-git-auth \
  --from-literal=username=<user> --from-literal=password=<password-or-token>
# (The Secret is optional: the Pod starts without it, and phebs names any
# ${GIT_HTTP_*} variable the ConfigMap needs but cannot find.)

# After removing a connection, the repository's data is kept with an orphaned
# marker. To delete it: temporarily set sync.cleanup_orphans: true in the
# ConfigMap → restart → set it back to false → restart.

# Verify (health, login, version and evidence packs, index status; optional
# EXPECT_VERSION/WAIT_REPO/Q). Everything past health needs ADMIN_PASSWORD
# (and ADMIN_EMAIL unless it is admin@example.com).
./verify.sh
EXPECT_VERSION=v0.3.30 WAIT_REPO=github.com/sourcegraph/zoekt Q='import' ./verify.sh

# Backup (the database is the only state that cannot be rebuilt; images and
# indexes can). -output names a new directory that must not exist yet. Copy it
# off the volume: a backup left on the PVC is lost with it.
b=phebs-backup-$(date -u +%Y%m%dT%H%M%SZ)
kubectl -n phebs exec deploy/phebs -c phebs -- \
  /opt/phebs/runtime/phebs backup -config /etc/phebs/phebs.yaml -output "/data/backups/$b"
pod=$(kubectl -n phebs get pod -l app=phebs -o jsonpath='{.items[0].metadata.name}')
kubectl -n phebs cp -c phebs "$pod:/data/backups/$b" "./$b"
kubectl -n phebs exec deploy/phebs -c phebs -- rm -rf "/data/backups/$b"

# Full reset (wipes accounts and indexes, back to first-run setup; the git
# credentials Secret survives)
kubectl -n phebs delete deploy/phebs pvc/phebs-data
kubectl apply -k k8s/
```

## Upgrading to a new release

The kit needs v0.3.28 or later. Older releases trusted the PID recorded in
`/data/.surreal-runtime.json`, so a restarted container could crash-loop
behind a stale file; the kit used to delete that file at startup and no longer
does.

1. Read the upgrade notes in the new release's `INSTALL.md`. All 16 pack
   release IDs changed in v0.3.30. Use the mapping to carry intentional
   revocations forward before startup and keep the old IDs for rollback.
2. Take a backup (see Day-2 operations).
3. Build and push the new tag with its own `PHEBS_VERSION` and
   `PHEBS_SHA256`. Touch the SurrealDB build args only when the repository's
   `.surrealdb-version` changed.
4. Set `newTag` in `k8s/kustomization.yaml`, run `kubectl apply -k k8s/`, and
   wait for the rollout.

## What the init container solves (do not remove casually)

**copy-config**: phebs refuses a named config file readable by group or other
(it expects 0600). ConfigMap volumes cannot provide that (the files are always
root-owned), so this init container copies the config to a private 0600 copy.

## Constraints and known limitations

- **Single replica**: the data directory is exclusively owned. phebs holds a
  lock on `/data/.surreal-runtime.lock` while it runs and refuses a second
  instance on the same data. So `replicas` cannot be raised, updates must use
  `Recreate`, and the service is briefly unavailable while the Pod is
  recreated. With a local-path volume the Pod is pinned to one node; that node
  going down takes the service with it.
- **Disk watermark**: phebs refuses to create indexes at ≥90% usage of the
  data volume's disk (soft watermark 80%).
- **Buf WIRE contract checks are unavailable in-container**: they need
  bubblewrap (`bwrap`), which the image does not install. Adding it would
  probably not be enough: the RuntimeDefault seccomp profile and the dropped
  capabilities normally block the user namespaces it creates. The WARNING in
  the logs is expected; everything else works.
- The [v0.3.30 package](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30)
  enables all 16 signed packs by default. Their validations expire at
  23:59:59 UTC on March 20, 2027. See the [upgrade and expiry guide](../docs/guides/OPERATIONS.md#pack-release-status-expiry-suspension-and-rollback-t484)
  for earlier releases, withdrawal and revocation.
- **Resources**: the shipped limits are 2 CPU / 4Gi as a starting point. Idle
  usage is far below that; indexing large repositories saturates the limits,
  and insufficient memory fails the index job — size accordingly.

## Single-node PostgreSQL

PostgreSQL 18 support began in v0.3.29. Use the
[verified v0.3.30 Linux amd64 package](https://github.com/bmeddeb/phebs/releases/tag/v0.3.30)
with one Phebs process, a dedicated database on the same host and
persistent local storage. Follow the [server guide](../docs/guides/OPERATIONS.md#single-node-postgresql-server)
for placement and upgrades.

The base kit uses SurrealDB. Use the [PostgreSQL overlay](postgresql/kustomization.yaml)
only for a new single-node installation. Build a local registry image with
the [PostgreSQL Dockerfile](postgresql/Dockerfile) and the unpacked release
as its context. Preserve the package modes and ensure UID 10001 can read
it. The image includes Git and omits the SurrealDB executable.

1. Follow the [database setup and upgrade guide](../docs/guides/OPERATIONS.md#provision-a-dedicated-postgresql-database).
   Set the TLS hostname of the co-located database and the repository in [phebs.yaml](postgresql/phebs.yaml).
   Use the same database, a trusted local CA path and a separate mode 0600
   migration config on the administration host. Run the matching
   `runtime/phebs migrate-postgres -config migrate.yaml` there before
   starting the server. Keep the migrator secret outside the cluster.
2. Build from the verified package directory. Set `package` to that
   directory and `image` to the registry reference. From the repository root
   run the following commands. Set the overlay's `newName` and `newTag`
   to match the image available to your cluster. The overlay targets the
   base kit's default replacement image name. Check both rendered images
   if you customized the base.

   ```sh
   docker build --platform linux/amd64 -f deploy/postgresql/Dockerfile -t "$image" "$package"
   kubectl kustomize deploy/postgresql
   ```

3. For plain Docker, mount an empty local volume at `/data`, the edited
   mode 0600 file owned by UID 10001 at `/etc/phebs/phebs.yaml`, and the
   trusted CA at `/etc/phebs-ca/root.pem`. Inject the runtime password from
   your secret manager. Use absolute source paths.

   ```sh
   docker run --name phebs-pg -p 127.0.0.1:3070:3070 \
     -v phebs-pg-data:/data -v "$config:/etc/phebs/phebs.yaml:ro" \
     -v "$ca:/etc/phebs-ca/root.pem:ro" -e PHEBS_DATABASE_PASSWORD "$image"
   ```

4. For Kubernetes, use a new namespace, one replica, Recreate and a
   node-local ReadWriteOnce PVC. Provide the CA and a file holding only
   the runtime password with no trailing newline. The copy init container
   installs the server config with mode 0600. The runtime Secret is
   required only in the server container.

   ```sh
   kubectl create namespace phebs-pg
   kubectl -n phebs-pg create configmap phebs-postgres-ca --from-file=root.pem="$ca"
   kubectl -n phebs-pg create secret generic phebs-runtime --from-file=password="$password_file"
   kubectl apply -k deploy/postgresql
   kubectl -n phebs-pg rollout status deploy/phebs
   kubectl -n phebs-pg port-forward svc/phebs 3070:80
   ```

Use one deployment path per database. Check `/readyz` and log in over
loopback or TLS. Preserve the PVC across restarts. Restart the deployment
after updating config or credentials. For upgrades scale to zero and wait
for pod termination before offline migration. Back up with the Phebs CLI
against the live server and its mounted directory. A database dump or
volume snapshot alone cannot restore the installation. Follow the
[paired recovery instructions](../docs/guides/OPERATIONS.md#postgresql-recovery).
The overlay does not provide failover, multi-writer support or a remote
latency guarantee.

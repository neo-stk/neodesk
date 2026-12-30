# NeoDesk Helm chart

Runs the NeoDesk server (signal, relay, API and web console in one process)
on Kubernetes, with one replica or several.

```sh
helm install neodesk deploy/helm/neodesk -n neodesk --create-namespace \
  --set publicHost=neodesk.example.com
```

One replica runs as the Docker image does, with SQLite on the volume. On
`helm upgrade` the old pod stops before the new one starts, so the server is
away for that time.

To go back to an older version, run `helm upgrade` with its `image.tag`.
`helm rollback` to a release made with the chart of 4.3.6 or older doesn't
work with one replica: that chart starts the old version beside the running
one, and the server refuses a second instance on SQLite. The running version
stays up meanwhile.

## Several replicas

```sh
helm install neodesk deploy/helm/neodesk -n neodesk --create-namespace \
  --set publicHost=neodesk.example.com \
  --set replicaCount=3 \
  --set postgresql.url='postgres://neodesk:<password>@db:5432/neodesk?sslmode=require' \
  --set valkey.url='rediss://default:<password>@valkey:6379/0' \
  --set persistence.accessMode=ReadWriteMany
```

The chart refuses more than one replica without PostgreSQL, Valkey and a
ReadWriteMany volume, and so does the server: a second instance on SQLite or
without Valkey stops at its start and names what is missing.

- **Valkey or Redis:** Valkey 8 and Redis 7 both work. `rediss://` turns TLS
  on; user and password go in the URL. Every key starts with
  `valkey.keyPrefix` and has a TTL. `valkey.enabled=true` starts a Valkey
  without persistence or password in the release, for tests only.
- **Secrets:** without `secrets.existingSecret` the chart makes a Secret with
  random `API_KEY`, `SESSION_SECRET`, `JWT_SECRET`, `REMOTE_TARGET_VAULT_KEY`
  and `NEODESK_CLUSTER_SECRET`. They stay the same on upgrades, and the
  Secret stays when the release is removed.
- **Key pair:** the first replica makes it on the volume. To bring your own,
  put `id_ed25519` and `id_ed25519.pub` in a Secret and set
  `keyPair.existingSecret`.
- **TLS:** `tls.existingSecret` mounts a `kubernetes.io/tls` Secret (for
  example from cert-manager) and sets `TLS_CERT` and `TLS_KEY`. A renewed
  certificate is read at the next start, so roll the pods after a renewal.
- **Upgrades:** pods are replaced one at a time. The new pod migrates the
  database under a PostgreSQL lock while the old ones keep serving. The
  console's own update and restart buttons are off in a cluster:
  `helm upgrade` with a new `image.tag`, or
  `kubectl rollout restart deployment/neodesk`.
- **Stopping a pod:** it reports not ready, leaves the pod registry, takes
  no new sessions and gives running relay sessions `shutdownGraceSeconds`
  to end.

Sessions keep running when Valkey goes away; new ones fail with a clear
message and the pods report not ready until it is back.

## Prometheus

Each pod serves `/metrics` on its API port (21121) and the console's on
3375. They answer only callers with the bearer token, an address in
`metrics.ipAllowlist`, or an API key with the metrics.view
permission (on 21121 only from an address in `API_ALLOW_FROM`)
(`metrics.public=true` drops the check). With the Prometheus Operator:

```sh
helm upgrade neodesk deploy/helm/neodesk -n neodesk --reuse-values \
  --set metrics.serviceMonitor.enabled=true \
  --set metrics.serviceMonitor.labels.release=kube-prometheus-stack \
  --set metrics.prometheusRule.enabled=true \
  --set metrics.prometheusRule.labels.release=kube-prometheus-stack
```

- **Token:** with a monitor on and no `metrics.token`, the chart makes a
  random token in the Secret `<release>-metrics`. The pods and the monitor
  read it from there. `metrics.existingSecret` and `metrics.existingSecretKey`
  name a Secret of your own instead.
- **Operator CRDs:** the ServiceMonitor, PodMonitor and PrometheusRule need
  the CRDs of `monitoring.coreos.com/v1`. Without them the chart stops with
  a message. `helm template` needs `--api-versions monitoring.coreos.com/v1`.
- **Own port:** `metrics.port=21130` moves the server's `/metrics` to a port
  of its own (`METRICS_LISTEN`) and the Service `<release>-metrics`. The
  API port stops serving it.
- **Annotations:** `metrics.annotations.enabled` sets `prometheus.io/scrape`,
  `port` and `path` on the pods. That Prometheus sends no token, so put its
  pod network in `metrics.ipAllowlist`, and set
  `metrics.prometheusRule.selector` to the labels of its job.
- **Alerts:** the PrometheusRule holds nine alerts, NeoDeskTargetDown to
  NeoDeskSignInFailures, with their thresholds under `metrics.prometheusRule`.
  More rules go in `metrics.prometheusRule.additionalRules`.
- **Groups:** `metrics.runtime`, `http`, `rendezvous`, `relay`, `db`, `auth`,
  `events`, `jobs` and `console` turn groups of metrics off one by one.

## Plain manifests

`deploy/kubernetes/neodesk.yaml` is this chart rendered for three replicas,
for clusters without Helm. CI checks that it matches the chart.

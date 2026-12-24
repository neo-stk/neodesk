# NeoDesk on Kubernetes without Helm

`neodesk.yaml` is the Helm chart in `deploy/helm/neodesk` rendered with
`values.yaml`: three replicas, an existing Secret, a ReadWriteMany volume and
an Ingress for the web console. CI renders it again on every change and fails
when the two differ, so it always matches the chart.

Several replicas need PostgreSQL, Valkey 8 or Redis 7, and a volume all pods
can write (NFS, CephFS, EFS, Azure Files). The website's Kubernetes page
explains how the replicas share the work.

## Before you apply it

1. Change `neodesk.example.com` (the address clients connect to, the
   `RELAY_SERVERS` value) and `console.example.com` (the Ingress host) in
   `neodesk.yaml`.
2. Make the namespace and the Secret the pods read:

   ```sh
   kubectl create namespace neodesk
   kubectl -n neodesk create secret generic neodesk-secrets \
     --from-literal=DATABASE_URL='postgres://neodesk:<password>@<host>:5432/neodesk?sslmode=require' \
     --from-literal=VALKEY_URL='rediss://default:<password>@<host>:6379/0' \
     --from-literal=NEODESK_CLUSTER_SECRET="$(openssl rand -hex 32)" \
     --from-literal=API_KEY="$(openssl rand -hex 32)" \
     --from-literal=SESSION_SECRET="$(openssl rand -hex 32)" \
     --from-literal=JWT_SECRET="$(openssl rand -hex 32)" \
     --from-literal=REMOTE_TARGET_VAULT_KEY="$(openssl rand -hex 32)" \
     --from-literal=METRICS_TOKEN="$(openssl rand -hex 32)"
   ```

   Keep these values: a new `SESSION_SECRET` signs everyone out, a new
   `REMOTE_TARGET_VAULT_KEY` makes stored target passwords unreadable.
3. `kubectl -n neodesk apply -f neodesk.yaml`

## Prometheus

Each pod serves `/metrics` on 21121 and the console's on 3375. They answer
only callers with the bearer token `METRICS_TOKEN` from the Secret, an
address in `METRICS_IP_ALLOWLIST`, or an API key with the metrics.view
permission (on 21121 only from an address in `API_ALLOW_FROM`). To add the
token to a Secret made without it:

```sh
kubectl -n neodesk patch secret neodesk-secrets --type merge \
  -p "{\"stringData\":{\"METRICS_TOKEN\":\"$(openssl rand -hex 32)\"}}"
kubectl -n neodesk rollout restart deployment/neodesk
```

With the Prometheus Operator, `kubectl -n neodesk apply -f monitoring.yaml`
adds the Service `neodesk-metrics`, a ServiceMonitor that sends the token,
and the NeoDesk alerts as a PrometheusRule. Change the label
`release: kube-prometheus-stack` in it to the one your Prometheus picks
monitors and rules by. A Prometheus that scrapes by annotations sends no
token: put `METRICS_IP_ALLOWLIST` with its pod network in the Secret
instead. The Helm chart's README lists all metrics settings.

## After a chart change

Run `deploy/kubernetes/render.sh` (it needs `helm`) and commit `neodesk.yaml`
and `monitoring.yaml`.

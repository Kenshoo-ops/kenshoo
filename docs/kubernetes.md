# Run it on Kubernetes

The Helm chart in `deployments/helm` runs kenshoo as a CronJob. Each run is one Pod: the kenshoo container plus a PostgreSQL sidecar that is the throwaway server (loopback only, nothing to configure). The image is pinned by digest and signed by the build pipeline.

Minimum values (everything else has a default):

```yaml
credentialsSecret: kenshoo-s3   # existing Secret with AWS_ACCESS_KEY_ID and AWS_SECRET_ACCESS_KEY
config:
  source:
    storage:
      bucket: db-backups
      region: <region>
      prefix: my-app/
      # endpoint: http://store.example.svc:3900   # for a self-hosted S3-compatible store
  checks:
    - name: users-not-empty
      sql: "SELECT count(*) FROM users"
      expect: "> 0"
networkPolicy:
  objectStore:   # required: where the object store is, see restore-isolation.md
    to:
      - ipBlock: {cidr: 203.0.113.0/24}
    ports:
      - {port: 443, protocol: TCP}
```

From a clone of this repository:

```sh
helm install kenshoo deployments/helm -f my-values.yaml
```

To keep a report of every run ([the results store](results-store.md)), add three things. The chart refuses to render if any is missing, so a typo cannot turn into a failed run every night:

```yaml
resultsCredentialsSecret: kenshoo-results   # a different Secret from credentialsSecret, with KENSHOO_RESULTS_ACCESS_KEY_ID and KENSHOO_RESULTS_SECRET_ACCESS_KEY
config:
  results:
    storage:
      type: s3
      bucket: kenshoo-results
      region: <region>
      prefix: my-app/runs/
networkPolicy:
  resultsStore:   # the policy must let the run reach the results store; name it even if it is the same server as objectStore
    to:
      - ipBlock: {cidr: 198.51.100.0/24}
    ports:
      - {port: 443, protocol: TCP}
```

The results Secret is refused when it is the same Secret as `credentialsSecret`, and when it is set without `config.results`.

The chart's NetworkPolicy and the one-off database role are explained in [Restore isolation](restore-isolation.md).

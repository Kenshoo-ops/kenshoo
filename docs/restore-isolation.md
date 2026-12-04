# Restore isolation

## What the restore runs as

A backup is code: `pg_restore` replays SQL. So for each run kenshoo creates a one-off role (`NOSUPERUSER`, owning only the throwaway database), restores and runs the checks as that role, then drops the database and the role. A hostile dump therefore cannot run programs or read files on the server. The price: a dump that creates an extension that is not marked trusted (such as `postgis`) cannot be restored by that role, unless the extension is already installed in the throwaway server's `template1`. kenshoo detects this before restoring and exits 1 with a reason, not 5.

## Network isolation

With the chart, the Pod gets a NetworkPolicy: all ingress is denied, and egress is allowed only to CoreDNS and to the object store you describe in `networkPolicy.objectStore`. A hostile backup therefore cannot reach the rest of the cluster or the internet. Rendering fails with a clear message if `objectStore.to` or `.ports` is missing; set `networkPolicy.enabled=false` to opt out.

- A policy matches Pod IPs and container ports after a Service's NAT. For an in-cluster store, name the store's Pods (labels) and their container port, not the Service.
- A policy cannot match a hostname. For a store outside the cluster, give its IP range with `ipBlock`; those ranges can change.
- It needs a CNI that enforces NetworkPolicy (k3s does by default). A CNI that ignores NetworkPolicy ignores this silently.
- DNS stays open, so a low-bandwidth channel through the cluster resolver remains.

The reasoning and the trade-offs are in [ADR-0005](https://github.com/Kenshoo-ops/kenshoo-platform/blob/main/docs/adr/0005-restore-isolation-role-and-network.md).

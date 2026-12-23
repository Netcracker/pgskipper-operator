This chapter describes how to deploy and use PostgreSQL in Disaster Recovery scheme.

# Overview

Disaster recovery (DR) uses an active PostgreSQL cluster and a standby PostgreSQL cluster at a separate site. See the [active-standby deployment configuration](active-standby-cluster.md#deployment).

![Postgres Service DR Scheme](../images/arch/pg-arch-on-prem-dr.png)

In case of maintenance, switchover, or failover, promote the standby cluster to active by changing the configuration. 

Previously, this action was fully manual. Now there is a high level Site Manager service which allows switching of the `active` and `standby` modes using the Postgres Service Site Manager.

**Note** In case of deployment in Active-Standby scheme it's possible to reach out PostgreSQL Leader instance via `pg-patroni-external.<POSTGRESQL_NAMESPACE>` service. Such service available on both sites in PostgreSQL Namespace.

**Note** For applications on both sites (Active and Standby) it's possible to connect to Active PostgreSQL by specifying the next PostgreSQL host: `pg-patroni-external.<POSTGRESQL_NAMESPACE>`. This service will always point to Active PostgreSQL.

**Note** Also, in case of using PostgreSQL DBaaS Adapter, you have to specify next parameter: `dbaas.pgHost` with value `pg-patroni-external.<POSTGRESQL_NAMESPACE>`.

# Prerequisites

* In case of two separate Postgres services already installed on two Kubernetes or OpenShift clusters (also can be deployed on different namespaces of the one cloud)
* Configuration below can be considered as additional part for [Installation Guide](../installation.md)
* **Openshift 4.X** Postgres Operator limits should be set to `limits.cpu=100m`  and `limits.memory=100Mi`.
* In case if `siteManager.httpAuth.enabled` is set to `true`, TokenReview rights should be granted to `postgres-sa` ServiceAccount in PostgreSQL Operator namespace.
* `siteManager.httpAuth.smNamespace` should be specified if custom name for site-manager NS is used.

# Permanent Replication Slot

Set `patroni.drPermanentSlot: true` in the existing `patroni-core` Helm values for both sites. This setting requires `patroni.useSlots: true`, which is the chart default. If your site values set `patroni.useSlots: false`, change it to `true`. Patroni keeps a permanent physical slot named after the cluster (`patroni` by default), and the standby connects to it using `primary_slot_name`.

Use the same `patroni.clusterName` on both sites when you customize the name. The slot name must match `^[a-z0-9_]{1,63}$`. If the cluster name doesn't match, the operator rejects the configuration before it creates the slot. Keep the slot enabled on both sites so either can serve as the WAL source after a switchover. If the remote standby falls behind, the slot retains WAL up to the configured checkpoint limit. Plan for the expected outage duration and available disk space using the [replication slot settings](../installation.md#replication-slots).

On the standby site, nothing consumes the slot, so it can also retain WAL up to `max_slot_wal_keep_size`. Size the standby `pg_wal` volume for this limit. The operator doesn't restrict the slot with `cluster_type: primary`. With that restriction, Patroni would create the slot only after a site becomes active, so the slot wouldn't exist yet when the former active site attaches as the new standby. Restricting the slot with `cluster_type: primary` was tested on PostgreSQL 18 and caused the DR switchover to fail because the required physical replication slot was missing on the standby site.

## Deployment Order

Deploy the active site before the standby site, and check the slot in between:

1. Install the active site with `patroni.drPermanentSlot: true` and wait for reconciliation to finish.
2. Confirm that the slot exists on the active leader. Replace `patroni` with `patroni.clusterName` if the deployment sets it:

   ```sql
   SELECT slot_name, slot_type, active FROM pg_replication_slots WHERE slot_name = 'patroni';
   ```

3. Install the standby site with `patroni.drPermanentSlot: true` and the `patroni.standbyCluster` configuration shown below.

A standby site that starts before the slot exists cannot attach to `primary_slot_name`, and it reports a missing-slot error until the slot appears.

## Disabling the Slot

Decommission DR before you set patroni.drPermanentSlot back to false. Shut down the standby PostgreSQL cluster and ensure that it cannot automatically restart before disabling the parameter on the active site.

Warning: Do not remove the patroni.standbyCluster configuration while the active cluster is running. This may promote the standby cluster to an independent primary and cause a split-brain situation.

Only an explicit `false` removes the operator-managed slot and clears `primary_slot_name`. If a custom resource omits `drPermanentSlot`, the operator leaves the existing slot and `primary_slot_name` unchanged. If the removal fails, for example because the slot is still in use, the operator reports the error and retries every minute.

## Major Upgrade

The permanent slot blocks the [major upgrade](major-upgrade.md) safety checks. Remove the slot before the upgrade and recreate it afterward:

1. Shut down and decommission the remote standby so that it can't restart automatically.
2. Set `patroni.drPermanentSlot: false` on the active site. Run the query from [Deployment Order](#deployment-order) and confirm that it returns no rows.
3. Perform the major upgrade on the active site.
4. Set `patroni.drPermanentSlot: true` on the active site. Run the same query and confirm that it returns the slot.
5. Rebuild the remote standby from the upgraded active site.

# Active Postgres Service on cluster-1

Use these `patroni-core` values on the active site and leave `patroni.standbyCluster` unset.

```yaml
patroni:
  useSlots: true
  drPermanentSlot: true
```

Configure Site Manager in the `patroni-services` values.

```yaml
siteManager:
  install: true
  activeClusterHost: "pg-patroni.postgres-service.svc.cluster-2.local"
  activeClusterPort: 5432
```
 **Note** `activeClusterHost` and `activeClusterPort` have params of opposite cluster to set `active host` when current patroni cluster is in `standby` mode.  

# Standby Postgres Service on cluster-2

Use these `patroni-core` values on the standby site. Set `patroni.standbyCluster.host` to the active site's PostgreSQL endpoint.

```yaml
patroni:
  useSlots: true
  drPermanentSlot: true
  standbyCluster:
    host: pg-patroni.postgres-service.svc.cluster-1.local
    port: 5432
```

Configure Site Manager in the `patroni-services` values.

```yaml
siteManager:
  install: true
  httpAuth:
    enabled: true
    smNamespace: "site-manager"
    smServiceAccountName: "sm-auth-sa"
  activeClusterHost: "pg-patroni.postgres-service.svc.cluster-1.local"
  activeClusterPort: 5432
```
**Note** `activeClusterHost` and `activeClusterPort` have params of opposite cluster to set `active host` when current patroni cluster is in `standby` mode.


## Rest API

All the PostgreSQL SM endpoints are secured via Kubernetes JWT Service Account Tokens. Token should be specified in Request Header.

### Get Status

Request:

```bash
curl -GET -H "Authorization: Bearer <TOKEN>" http://postgres-operator.{NAMESPACE}:8080/sitemanager
```

* "Authorization: Bearer" - header should be specified only in case `siteManager.httpAuth.enabled=true`.

`GET` `sitemanager` endpoint returns json with `mode` and it's `status` of current cluster

Response:

```json

{"mode": "active", "status": "done"}
```

* `mode`
    * `active` - Cluster is in the Active mode.
    * `standby` - Cluster is in the Standby mode.
    * `disabled` - Patroni Cluster disabled.
* `status`
    * `in progress` - Switch mode in progress.
    * `done` - Mode switched successfully.
    * `failed` - Switch mode failed.  


### Health

Request:

```bash
curl -GET -H "Authorization: Bearer <TOKEN>" http://postgres-operator.{NAMESPACE}:8080/health
```

* "Authorization: Bearer " - header should be specified only in case `siteManager.httpAuth.enabled=true`.

`GET` `sitemanager` endpoint returns json with `status` of current cluster.

Response:

```json
{"status": "up"}
```

* `status`
    * `up` - Postgres Service cluster is ready.
    * `down` - Almost all Postgres Service clusters are ready.
    * `degraded` - Postgres Service cluster is not ready.

### Switch Mode

Request:

```bash
curl -XPOST -d '{"mode": "active"}' -H "Authorization: Bearer <TOKEN>" -H "Content-Type: application/json" \
http://postgres-operator.{NAMESPACE}:8080/sitemanager
```

* "Authorization: Bearer " - header should be specified only in case `siteManager.httpAuth.enabled=true`.
* `mode`
  * `active` - Switch on Active mode.
  * `standby` - Switch on Standby mode.
  * `disabled` - Disable Patroni cluster.

Response:

```text
Successfully changed on active mode
```

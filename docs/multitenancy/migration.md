# Organization ownership migration

The target model has one owning organization per device, one canonical origin with organization paths, service-provider-initiated SAML, and a 60-second limit for active revocation. Organization IDs, device wire IDs and legacy record references stay the same through the migration.

## Release and recovery decisions

- Client baseline: compatibility testing starts with [NeoDesk Desktop desktop-v1.6.0-rc.1](https://github.com/neo-stk/neodesk-client/releases/tag/desktop-v1.6.0-rc.1), [NeoDesk Companion companion-v0.0.14](https://github.com/neo-stk/neodesk-client/releases/tag/companion-v0.0.14) and [RustDesk 1.5.3](https://github.com/rustdesk/rustdesk/releases/tag/1.5.3). Revocation enforcement needs client changes, so the builds that carry them replace this baseline when that work starts. Certification records the exact signed artifact digests and operating systems.
- Emergency recovery: the installation owner names recovery custodians in a separate recovery role. A custodian authorizes emergency recovery after signing in with separately managed strong MFA. Each use logs the custodian, affected scope, reason, actions and expiry. Legacy platform privileges stay only for accounts the installation owner approves, and only for the operations approved.
- Legacy API: the `/api/tenants` compatibility API stays for at least 90 days after the first stable release that enables production multitenancy and publishes the deprecation notice. The end date goes into the API documentation and a response header. During the window, requests go through the same authorizer and the verified legacy tenant cross-reference.

| Provider | Required certification |
| --- | --- |
| Entra ID | OIDC, SP-initiated SAML, SCIM Users and Groups |
| Okta | OIDC, SP-initiated SAML, SCIM Users and Groups |
| Keycloak | OIDC, SP-initiated SAML |
| LDAP/AD | Supported directory and TLS configurations, immutable directory IDs, group mapping, and private-network egress policy |

## Legacy identities and grants

Apply the mapping after reviewing effective grants, including database overrides and group ACLs. The backfill records the source table and record ID for each principal link, membership, role, group, allow and deny. Disabled accounts stay disabled. Every account signs in again at cutover.

| Legacy source | Mapping |
| --- | --- |
| Installation users | One principal per account ID. Membership comes only from an explicit organization account, a reviewed legacy tenant assignment, or the default organization when the snapshot establishes single-tenant ownership. Legacy username lookups keep working at compatibility entry points. |
| Standalone organization users | A separate principal per organization account ID, with membership in the recorded organization. Linking two accounts needs proof of both identities or audited administrative verification. Matching usernames or emails are only review hints. |
| Linked organization users | The explicit `server_user_id` link is kept and the installation principal is used. Each organization membership keeps its own role. Broken links and duplicate rows for the same principal and organization are held for review. |
| Organization roles | `owner`, `admin`, `operator` and `user` stay distinct tenant roles without a permission of their own beyond `org.view`. The rights an owner or admin has through the role today, the organization's device fields and its invitations, have no tenant permission yet. These and broader tenant administration rights need separate approval. Unknown roles are reviewed. |
| Installation `operator`, `viewer`, `guest_issuer` and `pro` | On a verified membership, the tenant-applicable grants and restrictions carry over with their provenance. The guest issuer keeps its narrower rights. RustDesk activation stays a separate capability without device access. |
| Installation `admin`, `super_admin`, `server_admin`, `global_admin`, and accounts with the server admin flag | Each account is reviewed. Tenant access comes from reviewed memberships and roles, platform operations from explicit grants. Shared administrator logins are replaced by individual accounts before platform access is enabled. |
| Custom roles and permission overrides | Tenant-applicable permissions and denies are cloned into tenant-local roles after the membership and targets are checked. Platform permissions are reviewed separately. Unknown roles and unclassified permissions are held until mapped. |
| Group memberships, group ACLs and individual peer grants | Grantee, target, operation and provenance carry over once both sides resolve in the same organization. A legacy group is split by verified ownership. Deny and access-narrowing rules keep working. |
| API keys, service accounts, automation identities and enrollment credentials | The owning organization and source authority are resolved, then scoped credentials are reissued. Platform service operations need explicit approval. Unscoped credentials end at cutover. |
| Installation-level directory and SSO accounts | The immutable provider identity is verified, or the account re-enrolls. New bindings use connection, issuer and immutable subject. A legacy provider name and username only say which account needs review. |
| Platform operators | A named principal with a separate least-privilege platform grant. Emergency recovery authority is recorded apart from ordinary platform privileges. |

## Read-only preview

```sh
neodesk-server migrate -mode ownership-preview -src /path/to/neodesk.db > ownership.json
neodesk-server migrate -mode ownership-preview -src 'postgresql://migration-reader@db/neodesk' > ownership.json
```

The command writes the report as JSON to stdout and a summary to stderr. It never writes to the database or to recording files. SQLite is opened read-only in one transaction. PostgreSQL uses a repeatable-read, read-only transaction in the connection's current schema, with row security off so the preview fails instead of silently missing rows. Run it against the database that holds both server and console records; for an older installation with separate databases, assemble a consistent snapshot first. The PostgreSQL account needs read access to the whole schema.

The report has three parts:

- `findings`: one entry per organization, account, device, legacy tenant, legacy assignment, service identity, recording and orphaned recording piece. Each has a source table, record ID, disposition, reason code, and where known the organization and related record IDs. It never contains names, emails, hashes or other record contents.
- `history`: event tables (audit, connection, activity, billing and similar) grouped by source table and the organization recorded on the event, with the record count and the first and last record ID. These tables can hold millions of rows, so they are not listed one by one.
- `counts`: records per disposition across both. `direct` is an unambiguous mapping in this snapshot, `operator_decisions` needs review, and `hold` stays hidden from tenants until evidence resolves it.

How the preview decides:

- A default organization is proposed only when no table holds an organization or legacy tenant reference. Review the installation's history before approving it. On such an installation, unstamped history and recordings belong to the default organization.
- A device's owner comes from its organization assignment, or from the organization of the enrollment token it used. Several assignments, a token from another organization, or a missing device or organization put the device on hold. Overlapping legacy tenant and organization assignments need a verified cross-reference even when names or slugs agree.
- On an installation with explicit ownership, unstamped history is held until there is evidence from the time of the event. Billing ledger entries and work reports follow their billing session.
- Every administrator and every account with the server admin flag needs a review of its platform authority. Accounts named like a shared login (admin, root, support and similar) are marked `shared_admin_account_suspected`, disabled ones `account_disabled`.
- Recording assets are counted from the database metadata: stored piece bytes, orphaned pieces and logical header bytes. Check recording files and object-store bytes against the cutover snapshot separately.

## Backfill

```sh
neodesk-server migrate -mode ownership-backfill -src /path/to/neodesk.db -ownership-mappings review.json
```

The backfill writes the ownership tables next to the legacy ones and changes no legacy row. The server creates the empty tables at start. Nothing reads them for authorization until cutover sets the checkpoint to `active`; until then the authorizer answers that ownership is unavailable, except in an explicitly enabled pilot.

Each run takes a fresh snapshot, plans the result and compares the plan's digest with the one stored in `tenant_ownership_migration`. When the snapshot changed since the last run (devices enrolled, accounts added, a reviewed mapping supplied), the staged rows are rebuilt from the new plan. The work then runs in four stages, each in its own transaction and each ending at a checkpoint: organizations, principals with their memberships and roles, device owners, and the per-record findings with the history rules. A run that stops resumes at the next stage. The last stage checks that the tables hold what the plan says: one row per principal, device owner, record and history rule, every owned device in the server's registry, every membership in a known organization. Principal and default organization IDs derive from an installation ID stored at the first run, so a rebuild gives the same IDs.

The mappings file holds the decisions a person reviewed:

```json
{
  "legacy_tenants": [
    {"legacy_tenant_id": "7", "organization_id": "org-a", "evidence_id": "ticket-1234", "reviewed_by": "1"}
  ],
  "platform_grants": [
    {"user_id": "1", "operation": "server.config", "evidence_id": "ticket-1235", "reviewed_by": "1"}
  ]
}
```

`reviewed_by` is the ID of an enabled super admin. A legacy tenant mapping is kept in `tenant_legacy_tenants` once written, so later runs don't need the file again. Platform operations are the permissions that act on the whole installation: server configuration, API keys, attestation, creating and deleting organizations, metrics, the blocklist, audit chain verification, sign in as, and branding. No tenant role holds one.

What the backfill writes:

- A principal per installation account and per standalone organization account. A linked organization account uses its installation account's principal. Disabled accounts get a disabled principal.
- Memberships from explicit organization accounts, reviewed legacy tenant assignments, and on a single-tenant installation the default organization. Each membership gets `org.view`, the tenant permissions of the account's installation role (the built-in set or the stored overrides, as the permission check decides them today). The organization role is assigned too and adds no permission. Every role assignment records the legacy table and record it came from.
- One owner per device for the devices the plan resolved. Held devices get no owner, so no organization reaches them.
- A history rule per event table: on a single-tenant installation the default organization owns unstamped records; otherwise they stay held. A record with an organization belongs to that organization.

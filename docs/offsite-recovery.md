# Off-site recovery

`neodesk-server backup --offsite` captures the SQLite or PostgreSQL database,
NeoDesk configuration, and recording bytes. It reads the database snapshot
to find the recording pieces, including ones in previously configured folders
and S3 buckets. The S3 identity configured in NeoDesk needs read access to
those objects. The daily job publishes a data snapshot after the corresponding
key snapshot is available. The restore command uses that exact key snapshot.

## Set up the daily backup

1. Install restic 0.18 or newer on the backup host and the recovery host.
   For PostgreSQL, install `pg_dump` from the source server's major version
   or newer on the backup host. Use a destination PostgreSQL version that can load a
   dump from the source.
2. Initialize two restic repositories in separate storage accounts or on
   separate storage services away from the NeoDesk host. Give each a distinct
   password and access credentials. Save both repository addresses, password
   files, and a way to regain storage access in a recovery vault accessible
   after losing the host. The key repository holds `recordings.key`, the
   device vault key, server identity, TLS private keys, and configuration
   that can contain credentials. Keep access to it separate from data-repository
   access. Back up or replicate each repository as a unit according to your
   storage provider's retention controls.
3. Give the backup service account read access to the running installation
   and to two private repository environment files. Use the same variable
   names with separate values in each file. For example, the data repository
   environment file for an S3-compatible service contains

   ```dotenv
   RESTIC_REPOSITORY=s3:https://backup.example.net/neodesk-data/production
   RESTIC_PASSWORD_FILE=/etc/neodesk/private/data-repository.password
   AWS_ACCESS_KEY_ID=<data repository identity>
   AWS_SECRET_ACCESS_KEY=<data repository secret>
   AWS_DEFAULT_REGION=<region>
   ```

   Load each file separately in a shell and run `restic init` once per
   repository. The command accepts restic backends such as S3, SFTP and REST.
   Use absolute paths for both environment and password files. When using S3,
   the scheduled job needs permission to write repository objects and remove
   restic locks and temporary snapshot records.
4. Create `/etc/neodesk/offsite.json` with the same installation name you
   will use on the recovery host. `staging_directory` is optional and defaults
   to the OS temporary directory. If set, it must already exist and have room
   for the database and stored recording bytes. Use an encrypted volume for
   staging because the database, configuration, and any unencrypted recording
   pieces are readable there by the backup account until the job cleans up.

   ```json
   {
     "installation": "production",
     "data_repository_env": "/etc/neodesk/private/data-repository.env",
     "key_repository_env": "/etc/neodesk/private/key-repository.env",
     "staging_directory": "/var/lib/neodesk-offsite",
     "configuration_files": [],
     "environment_keys": []
   }
   ```

   The job reads `NEODESK_ENV_FILE`, the NeoDesk template's environment
   variables, and the source environment for the names in `environment_keys`.
   Supply the same working directory and effective settings as the live
   service, including `KEY_FILE` and the database URL if the live service uses
   command-line overrides. Add absolute paths to additional deployment files
   such as a Compose file, proxy configuration, or service overrides in
   `configuration_files`. Recovery places copies under `deployment/` using
   their original file names. Keep the off-site repository access files in
   the recovery vault.
5. On systemd, install the two units from `deploy/systemd/`. Adjust the service
   paths and account to match the installation. `/etc/neodesk/offsite-source.env`
   can override the source environment and `NEODESK_ENV_FILE`. Run the first
   backup, check that it prints a snapshot ID in the journal, then enable the
   daily timer. It runs around 02:00 UTC and catches up on a missed run.

   ```sh
   sudo systemctl daemon-reload
   sudo systemctl start neodesk-offsite-backup.service
   sudo journalctl -u neodesk-offsite-backup.service -n 25
   sudo systemctl enable --now neodesk-offsite-backup.timer
   ```

   With Docker or Kubernetes, schedule the same backup command once per
   installation, using a job with restic, the live database connection,
   and mounts for the source state and configuration. Give the job the same
   environment as NeoDesk. A missed or failed job should alert the operator.

The job can run while NeoDesk is serving. A recording removed during capture
can cause the job to fail. Retry a failed capture. Quiesce recording writers
and retention jobs during a capture that needs a fixed point across the
database and recording storage. A failed transfer leaves earlier completed
snapshots available. When applying retention to restic, keep every key
snapshot referenced by the retained data snapshots. The reference is
`key_snapshot` in `/neodesk-recovery/recovery.json` in each data snapshot.

## Restore on a fresh server

1. Install the same NeoDesk version as the source, restic, and any PostgreSQL
   tools needed. Recover the repository credentials and create an off-site
   configuration with the original `installation` and the recovered
   repository environment file paths. Restore into a new directory on a
   volume with enough room. Run as the service account or set ownership of
   the recovered directory before starting NeoDesk.
2. Run the restore. Omit `--snapshot` for the latest completed backup, or
   pass the full ID printed by a successful backup. For PostgreSQL, first
   provision an empty database for NeoDesk and set
   `NEODESK_RESTORE_DATABASE_URL` to that destination's URL. The restore
   imports the dump with one transaction. SQLite restores to a file in the
   target directory.

   ```sh
   neodesk-server restore --offsite /etc/neodesk/offsite.json \
     --target /srv/neodesk-recovered
   ```

3. The command prints the path to the restored `console/.env`. Review external
   service endpoints and any deployment-specific paths, then set the service's
   `NEODESK_ENV_FILE` to that path and point its working directory to the
   restored `server/` directory. Start NeoDesk with the restored settings.
   NeoDesk serves recovered session recordings from the target filesystem,
   including recordings that originally used S3. New recordings use that
   filesystem until you change the storage settings.
4. In Recordings, open a recording that originally used S3 and play or seek
   through it. Open a connection to a test device with a saved credential and
   verify that it signs in with the restored credential. For a drill, isolate
   the recovered instance from production traffic and test without access to
   the original recording bucket.

The automated drill is `go test . -run '^TestOffsiteRecovery$' -v` from
`neodesk-server`. Set `NEODESK_DRILL_S3` to a disposable S3-compatible test
endpoint with `recordings` and `old-recordings` buckets. The fixture uses
`drill-access` and `drill-s3-secret` for S3. Set `NEODESK_DRILL_POSTGRES` to a
disposable PostgreSQL server URL with permission to create databases to run
the PostgreSQL variant. Set `NEODESK_DRILL_REST_DATA` and
`NEODESK_DRILL_REST_KEYS` to two test restic REST backends to exercise remote
storage. The drill deletes its source objects before starting the recovered
server and checks that it can read the recordings and answer a new device
sign-in challenge.

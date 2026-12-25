# Backups and upgrades

Back up the database and the files: the `floox-data` volume, or your PostgreSQL database, S3 bucket
and `secret.key`. With the bundled dex, also `dex-data`; the all-in-one image keeps everything in its
one data folder, passwords in `dex.db`. Losing `secret.key` signs everyone out and
loses stored passwords and API keys.

Database changes are applied at startup. Back up before upgrading. Versions follow
[SemVer](https://semver.org): only a new major version needs changes to your setup, and its release
notes say which.

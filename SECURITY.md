# Security policy

## Supported versions

The latest release receives security fixes. Older releases are not supported.

## Reporting a vulnerability

Please do not open a public issue for a security problem. Use GitHub's private
vulnerability reporting:

<https://github.com/AnshGour16/migrate-check/security/advisories/new>

Include the version (`migrate-check version`), the input SQL or stats file, the
command line, and the observed output. If the issue is a false `SAFE`, include
the schema and table size that trigger it.

## Scope

Security-relevant issues include:

- a migration reported `SAFE` that can take a blocking lock or rewrite a table;
- a crash or hang caused by untrusted SQL;
- a supply-chain issue in the release binaries or composite action;
- a path traversal or file-write issue in baseline or SARIF output.

The analyzer does not connect to a database and does not execute migrations.
SQL injection into a target database is out of scope by design.

## Response

Reports are acknowledged on a best-effort basis, usually within seven days.
Please give the maintainer time to ship a fix before public disclosure.

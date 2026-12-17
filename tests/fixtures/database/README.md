# Database integration fixture

Run `bash tests/fixtures/database/run.sh` from the repository or pass a command to run against the same fixture. The script creates a temporary Compose project with one SSH server, six transport fixtures and a PostgreSQL 18 instance for native backup and restore. It removes the project, test volumes and SSH keys when the command exits.

| Route | MySQL | PostgreSQL |
| --- | --- | --- |
| SSH host loopback | `127.0.0.1:3306` | `127.0.0.1:5432` |
| Docker bridge | Container ID from the test environment | Container ID from the test environment |
| Socket only | `/sockets/mysql/mysqld.sock` | `/sockets/postgres/.s.PGSQL.5432` |

The fixture publishes only SSH on a random localhost port. It mounts the local Docker API socket into the test SSH server for real container discovery. Access uses a fresh key pair for each run. A second key has forwarding disabled for permission tests.

# testpostgres

PostgreSQL for the database tests. The tests of a package share one server; each test has a database of its own, dropped
after it. The migrations run once a package.

| Function | Gives | For |
|---|---|---|
| `StartMigrated(t)` | a database with every migration applied (a copy of the template) | the default |
| `Start(t)` | an empty database | the tests of the migrations, which apply them from the start |

How it works:

1. `go test` runs each package in a process of its own. The first test that asks opens the server: the one
   `CORE_TEST_POSTGRES_URL` names (CI), else a container.
2. The first `StartMigrated` creates the process's template database, migrates it and closes it to connections: no test
   can change it, and `CREATE DATABASE … TEMPLATE` needs a template without sessions.
3. Each test gets `CREATE DATABASE coretest_<pid>_<n> TEMPLATE …`, then `DROP DATABASE … WITH (FORCE)`.
4. No test owns the container, so no `t.Cleanup` stops it. Its main process is a `cat` on the test process's pipe: when
   the process ends the pipe closes, the container stops and `--rm` removes it. On a server that outlives the tests,
   the next process drops the templates of processes that ended.
5. Without Docker, or with Docker not running, the tests skip (CI fails on a skip). A container that does not start
   fails them, with the end of its output.

Roles, settings and databases a test creates itself are the server's: other tests see them, so give them names of their
own and drop them.

#!/usr/bin/env python3
"""Run the mixed PostgreSQL + Temporal workflow runtime acceptance."""
import os
import signal
import socket
import subprocess
import time
import uuid


def run(args, **kwargs):
    return subprocess.run(args, check=True, text=True, **kwargs)


def port(name, container_port):
    return run(["docker", "port", name, container_port], capture_output=True).stdout.strip().rsplit(":", 1)[1]


def wait_tcp(host, value, deadline):
    while time.monotonic() < deadline:
        try:
            with socket.create_connection((host, value), timeout=1):
                return
        except OSError:
            time.sleep(0.2)
    raise RuntimeError(f"TCP readiness deadline exceeded for {host}:{value}")


def wait_postgres(name, database, deadline):
    while time.monotonic() < deadline:
        ready = subprocess.run(
            ["docker", "exec", name, "psql", "-U", "postgres", "-d", database, "-c", "SELECT 1"],
            capture_output=True, text=True, check=False)
        if ready.returncode == 0:
            return
        time.sleep(0.2)
    raise RuntimeError(f"PostgreSQL readiness deadline exceeded for {name}")


def wait_temporal_namespace(name, deadline):
    while time.monotonic() < deadline:
        logs = subprocess.run(["docker", "logs", name], capture_output=True, text=True, check=False)
        if "Default namespace default registration complete." in (logs.stdout + logs.stderr):
            return
        time.sleep(1)
    raise RuntimeError("Temporal default namespace readiness deadline exceeded")


def terminate(signum, _frame):
    raise SystemExit(128 + signum)


def main():
    signal.signal(signal.SIGTERM, terminate)
    suffix = uuid.uuid4().hex[:12]
    pg = "lantai-mixed-" + suffix + "-pg"
    temporal_pg = "lantai-mixed-" + suffix + "-temporal-pgdb"
    nats = "lantai-mixed-" + suffix + "-nats"
    temporal = "lantai-mixed-" + suffix + "-temporal"
    created = []
    try:
        created.append(pg)
        run(["docker", "run", "--rm", "-d", "--name", pg, "--label", "lantai.test=mixed-runtime",
             "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data",
             "-e", "POSTGRES_PASSWORD=p0test", "-e", "POSTGRES_DB=lantai_test",
             "postgres:16", "-c", "max_connections=400"])
        created.append(nats)
        run(["docker", "run", "--rm", "-d", "--name", nats, "--label", "lantai.test=mixed-runtime",
             "-p", "127.0.0.1::4222", "nats:2", "-js"])
        created.append(temporal_pg)
        run(["docker", "run", "--rm", "-d", "--name", temporal_pg, "--label", "lantai.test=mixed-runtime",
             "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data",
             "-e", "POSTGRES_PASSWORD=p0test", "-e", "POSTGRES_DB=postgres",
             "postgres:16", "-c", "max_connections=400"])
        deadline = time.monotonic() + 60
        wait_postgres(pg, "lantai_test", deadline)
        wait_postgres(temporal_pg, "postgres", deadline)
        pg_port = port(pg, "5432/tcp")
        nats_port = port(nats, "4222/tcp")
        temporal_pg_port = port(temporal_pg, "5432/tcp")

        created.append(temporal)
        run(["docker", "run", "--rm", "-d", "--name", temporal, "--label", "lantai.test=mixed-runtime",
             "-p", "127.0.0.1::7233",
             "-e", "DB=postgres12", "-e", "POSTGRES_SEEDS=host.docker.internal",
             "-e", "DB_PORT=" + temporal_pg_port, "-e", "POSTGRES_USER=postgres", "-e", "POSTGRES_PWD=p0test",
             "-e", "DBNAME=temporal", "-e", "VISIBILITY_DBNAME=temporal_visibility",
             "temporalio/auto-setup:latest"])
        temporal_port = port(temporal, "7233/tcp")
        temporal_deadline = time.monotonic() + 180
        wait_tcp("127.0.0.1", int(temporal_port), temporal_deadline)
        wait_temporal_namespace(temporal, temporal_deadline)

        test_env = os.environ.copy()
        test_env["LANTAI_TEST_DB_DSN"] = "postgres://postgres:p0test@127.0.0.1:" + pg_port + "/lantai_test?sslmode=disable"
        test_env["LANTAI_TEST_NATS_URL"] = "nats://127.0.0.1:" + nats_port
        test_env["LANTAI_TEMPORAL_HOST_PORT"] = "127.0.0.1:" + temporal_port
        test_env["LANTAI_TEMPORAL_NAMESPACE"] = "default"
        test_env["LANTAI_MIXED_RUNTIME"] = "1"
        test_env["LANTAI_MIXED_RUNTIME_RUNS"] = os.environ.get("LANTAI_MIXED_RUNTIME_RUNS", "100")
        report_path = os.environ.get("LANTAI_MIXED_RUNTIME_REPORT", "docs/measurements/p0/mixed-workflow-runtime-100-20261219.json")
        test_env["LANTAI_MIXED_RUNTIME_REPORT"] = os.path.abspath(report_path)
        run(["make", "migrate-test-up"], env=test_env, timeout=60)
        run(["go", "test", "-tags=integration,mixed_runtime", "./internal/platform",
             "-run", "^TestMixedWorkflowBackendsRunTogether$", "-v", "-count=1", "-timeout=3m"],
            env=test_env, timeout=240)
        if os.environ.get("LANTAI_WORKFLOW_ENGINE_PROCESS") == "1":
            run(["go", "test", "-tags=integration,workflow_engine_process", "./internal/platform",
                 "-run", "^TestWorkflowEngineProcessMixedRuntime$", "-v", "-count=1", "-timeout=4m"],
                env=test_env, timeout=300)
            print("PG16 + JetStream + Temporal mixed runtime and Bald process acceptance passed", flush=True)
        else:
            print("PG16 + JetStream + Temporal mixed runtime acceptance passed", flush=True)
    finally:
        remaining = []
        for name in reversed(created):
            subprocess.run(["docker", "rm", "-f", name], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            result = subprocess.run(["docker", "inspect", name], capture_output=True, check=False)
            if result.returncode == 0:
                remaining.append(name)
        if remaining:
            raise RuntimeError("Temporary containers were not removed: " + ", ".join(remaining))
        print("Temporary mixed runtime containers removed", flush=True)


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        raise SystemExit(error.returncode) from None

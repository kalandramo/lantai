#!/usr/bin/env python3
"""Run the Temporal workflow load against disposable PG, NATS and Temporal containers."""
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
    pg = "lantai-temporal-load-" + suffix + "-pg"
    temporal_pg = "lantai-temporal-load-" + suffix + "-temporal-pgdb"
    nats = "lantai-temporal-load-" + suffix + "-nats"
    temporal = "lantai-temporal-load-" + suffix + "-temporal"
    created = []
    try:
        created.append(pg)
        run(["docker", "run", "--rm", "-d", "--name", pg, "--label", "lantai.test=temporal-load",
             "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data",
             "-e", "POSTGRES_PASSWORD=p0test", "-e", "POSTGRES_DB=lantai_test",
             "postgres:16", "-c", "max_connections=400"])
        created.append(nats)
        run(["docker", "run", "--rm", "-d", "--name", nats, "--label", "lantai.test=temporal-load",
             "-p", "127.0.0.1::4222", "nats:2", "-js"])
        created.append(temporal_pg)
        run(["docker", "run", "--rm", "-d", "--name", temporal_pg, "--label", "lantai.test=temporal-load",
             "-p", "127.0.0.1::5432", "--tmpfs", "/var/lib/postgresql/data",
             "-e", "POSTGRES_PASSWORD=p0test", "-e", "POSTGRES_DB=postgres",
             "postgres:16", "-c", "max_connections=400"])
        deadline = time.monotonic() + 60
        while True:
            ready = subprocess.run(["docker", "exec", pg, "psql", "-U", "postgres", "-d", "lantai_test", "-c", "SELECT 1"], capture_output=True, text=True, check=False)
            if ready.returncode == 0:
                break
            if time.monotonic() > deadline:
                raise RuntimeError("PostgreSQL readiness deadline exceeded")
            time.sleep(0.2)
        pg_port = port(pg, "5432/tcp")
        nats_port = port(nats, "4222/tcp")
        temporal_pg_deadline = time.monotonic() + 60
        while True:
            ready = subprocess.run(["docker", "exec", temporal_pg, "psql", "-U", "postgres", "-d", "postgres", "-c", "SELECT 1"], capture_output=True, text=True, check=False)
            if ready.returncode == 0:
                break
            if time.monotonic() > temporal_pg_deadline:
                raise RuntimeError("Temporal PostgreSQL readiness deadline exceeded")
            time.sleep(0.2)
        temporal_pg_port = port(temporal_pg, "5432/tcp")
        created.append(temporal)
        run(["docker", "run", "--rm", "-d", "--name", temporal, "--label", "lantai.test=temporal-load",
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
        test_env["LANTAI_LOAD_DISPOSABLE"] = "1"
        run(["make", "migrate-test-up"], env=test_env, timeout=60)
        run(["go", "test", "-tags=integration,temporal_load", "./internal/platform", "-run", "^TestTemporalWorkflowExecutionLoad$", "-v", "-count=1", "-timeout=25m"], env=test_env, timeout=1550)
        print("PG16 + JetStream + Temporal workflow load passed", flush=True)
    finally:
        remaining = []
        for name in reversed(created):
            subprocess.run(["docker", "rm", "-f", name], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            result = subprocess.run(["docker", "inspect", name], capture_output=True, check=False)
            if result.returncode == 0:
                remaining.append(name)
        if remaining:
            raise RuntimeError("Temporary containers were not removed: " + ", ".join(remaining))
        print("Temporary Temporal load containers removed", flush=True)


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        raise SystemExit(error.returncode) from None

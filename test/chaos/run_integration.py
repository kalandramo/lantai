#!/usr/bin/env python3
"""Run integration acceptance against disposable PG16 and JetStream containers."""
import argparse
import os
import signal
import subprocess
import time
import uuid


def run(args, **kwargs):
    return subprocess.run(args, check=True, text=True, **kwargs)


def terminate(signum, _frame):
    raise SystemExit(128 + signum)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--suite", choices=["integration", "workflow-load"], default="integration")
    args = parser.parse_args()
    signal.signal(signal.SIGTERM, terminate)
    suffix = uuid.uuid4().hex[:12]
    pg = "lantai-p0-it-" + suffix + "-pg"
    nats = "lantai-p0-it-" + suffix + "-nats"
    created = []
    try:
        created.append(pg)
        run(["docker", "run", "--rm", "-d", "--name", pg,
             "--label", "lantai.test=p0", "-p", "127.0.0.1::5432",
             "--tmpfs", "/var/lib/postgresql/data",
             "-e", "POSTGRES_PASSWORD=p0test", "-e", "POSTGRES_DB=lantai_test",
             "postgres:16", "-c", "max_connections=300"])
        created.append(nats)
        run(["docker", "run", "--rm", "-d", "--name", nats,
             "--label", "lantai.test=p0", "-p", "127.0.0.1::4222", "nats:2", "-js"])
        deadline = time.monotonic() + 45
        while True:
            ready = subprocess.run(
                ["docker", "exec", pg, "psql", "-U", "postgres", "-d", "lantai_test", "-c", "SELECT 1"],
                capture_output=True, text=True, check=False)
            if ready.returncode == 0:
                break
            if time.monotonic() > deadline:
                raise RuntimeError("PostgreSQL 16 readiness deadline exceeded")
            time.sleep(0.2)
        pg_port = run(["docker", "port", pg, "5432/tcp"], capture_output=True).stdout.strip().rsplit(":", 1)[1]
        nats_port = run(["docker", "port", nats, "4222/tcp"], capture_output=True).stdout.strip().rsplit(":", 1)[1]
        test_env = os.environ.copy()
        test_env["LANTAI_TEST_DB_DSN"] = "postgres://postgres:p0test@127.0.0.1:" + pg_port + "/lantai_test?sslmode=disable"
        test_env["LANTAI_TEST_NATS_URL"] = "nats://127.0.0.1:" + nats_port
        run(["make", "migrate-test-up"], env=test_env, timeout=60)
        if args.suite == "workflow-load":
            test_env["LANTAI_LOAD_DISPOSABLE"] = "1"
            run(["make", "workflow-execution-load"], env=test_env, timeout=1900)
        else:
            run(["make", "test-integration"], env=test_env, timeout=180)
        print("PG16 + JetStream " + args.suite + " acceptance passed", flush=True)
    finally:
        remaining = []
        for name in reversed(created):
            subprocess.run(["docker", "rm", "-f", name], check=False, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            result = subprocess.run(["docker", "inspect", name], capture_output=True, check=False)
            if result.returncode == 0:
                remaining.append(name)
        if remaining:
            raise RuntimeError("Temporary containers were not removed: " + ", ".join(remaining))
        print("Temporary test containers removed", flush=True)


if __name__ == "__main__":
    try:
        main()
    except subprocess.CalledProcessError as error:
        raise SystemExit(error.returncode) from None

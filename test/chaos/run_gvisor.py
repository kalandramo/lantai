#!/usr/bin/env python3
"""Run the OCI lifecycle test with a pinned gVisor release in a disposable Linux container."""
import os
import pathlib
import subprocess
import tempfile
import uuid

ROOT = pathlib.Path(__file__).resolve().parents[2]
RUNSC_RELEASE = "20261207.4"


def run_gvisor_test() -> None:
    with tempfile.TemporaryDirectory(prefix="lantai-gvisor-") as temporary:
        binary = pathlib.Path(temporary) / "gvisor-integration.test"
        env = os.environ.copy()
        env.update({"CGO_ENABLED": "0", "GOOS": "linux", "GOARCH": "arm64"})
        subprocess.run(
            ["go", "test", "-c", "-tags=gvisor_integration", "-o", str(binary), "./internal/sandbox/gvisor"],
            cwd=ROOT,
            env=env,
            check=True,
            timeout=180,
        )
        container = "lantai-gvisor-" + uuid.uuid4().hex[:12]
        script = f'''set -eu
apt-get update -qq
apt-get install -y -qq ca-certificates curl zstd >/dev/null
arch=$(uname -m)
cd /tmp
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/{RUNSC_RELEASE}/$arch/gvisor.tar.zstd
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/{RUNSC_RELEASE}/$arch/gvisor.tar.zstd.sha512
sha512sum -c gvisor.tar.zstd.sha512
tar --zstd -xf gvisor.tar.zstd -C /usr/local/bin
cp /mnt/gvisor-integration.test /tmp/gvisor-integration.test
chmod +x /tmp/gvisor-integration.test
mkdir -p /tmp/runsc-wrapper
printf '#!/bin/sh\nif [ "${{LANTAI_GVISOR_IGNORE_CGROUPS:-1}}" = 1 ]; then set -- -ignore-cgroups "$@"; fi\nexec /usr/local/bin/runsc "$@"\n' > /tmp/runsc-wrapper/runsc
chmod +x /tmp/runsc-wrapper/runsc
PATH=/tmp/runsc-wrapper:$PATH LANTAI_RUNSC_INTEGRATION=1 /tmp/gvisor-integration.test -test.run '^TestRunscOCILifecycle$' -test.v
'''
        subprocess.run(
            [
                "docker", "run", "--rm", "--name", container, "--privileged",
                "--platform", "linux/arm64", "-v", f"{binary}:/mnt/gvisor-integration.test:ro",
                "ubuntu:24.04", "bash", "-lc", script,
            ],
            cwd=ROOT,
            check=True,
            timeout=300,
        )


if __name__ == "__main__":
    run_gvisor_test()

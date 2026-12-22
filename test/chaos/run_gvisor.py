#!/usr/bin/env python3
"""Run the OCI lifecycle test with a pinned gVisor release in a disposable Linux container."""
import os
import pathlib
import subprocess
import tempfile
import uuid

ROOT = pathlib.Path(__file__).resolve().parents[2]
RUNSC_RELEASE = "20261207.4"
DENO_RELEASE = "2.9.3"


def run_gvisor_test() -> None:
    ignore_cgroups = os.environ.get("LANTAI_GVISOR_IGNORE_CGROUPS", "1")
    if ignore_cgroups not in {"0", "1"}:
        raise ValueError("LANTAI_GVISOR_IGNORE_CGROUPS must be 0 or 1")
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
apt-get install -y -qq ca-certificates curl unzip zstd >/dev/null
arch=$(uname -m)
cd /tmp
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/{RUNSC_RELEASE}/$arch/gvisor.tar.zstd
curl -fsSLO https://storage.googleapis.com/gvisor/releases/release/{RUNSC_RELEASE}/$arch/gvisor.tar.zstd.sha512
sha512sum -c gvisor.tar.zstd.sha512
tar --zstd -xf gvisor.tar.zstd -C /usr/local/bin
curl --retry 5 --retry-all-errors --retry-delay 2 -fsSLO https://github.com/denoland/deno/releases/download/v{DENO_RELEASE}/deno-aarch64-unknown-linux-gnu.zip
curl --retry 5 --retry-all-errors --retry-delay 2 -fsSLO https://github.com/denoland/deno/releases/download/v{DENO_RELEASE}/deno-aarch64-unknown-linux-gnu.zip.sha256sum
sha256sum -c deno-aarch64-unknown-linux-gnu.zip.sha256sum
unzip -qo deno-aarch64-unknown-linux-gnu.zip -d /usr/local/bin
chmod +x /usr/local/bin/deno
deno --version
deno cache --frozen --config=/mnt/sdk/typescript/deno.json /mnt/sdk/typescript/host/main.ts /mnt/sdk/typescript/examples/uppercase.ts
cp /mnt/gvisor-integration.test /tmp/gvisor-integration.test
chmod +x /tmp/gvisor-integration.test
cp /mnt/gvisor-integration.test /usr/local/bin/gvisor-integration.test
chmod +x /usr/local/bin/gvisor-integration.test
mkdir -p /tmp/runsc-wrapper
printf '#!/bin/sh\nif [ "${{LANTAI_GVISOR_IGNORE_CGROUPS:-1}}" = 1 ]; then set -- -ignore-cgroups "$@"; fi\nexec /usr/local/bin/runsc "$@"\n' > /tmp/runsc-wrapper/runsc
chmod +x /tmp/runsc-wrapper/runsc
PATH=/tmp/runsc-wrapper:$PATH LANTAI_RUNSC_INTEGRATION=1 /tmp/gvisor-integration.test -test.run '^TestRunsc(OCI|WarmPool)Lifecycle$' -test.v
'''
        subprocess.run(
            [
                "docker", "run", "--rm", "--name", container, "--privileged",
                *(["--cgroupns=host"] if ignore_cgroups == "0" else []),
                "--platform", "linux/arm64", "-v", f"{binary}:/mnt/gvisor-integration.test:ro",
                "-v", f"{ROOT / 'sdk/typescript'}:/mnt/sdk/typescript:ro",
                "-v", f"{ROOT / 'proto'}:/mnt/proto:ro",
                "-e", f"LANTAI_GVISOR_IGNORE_CGROUPS={ignore_cgroups}",
                "ubuntu:24.04", "bash", "-lc", script,
            ],
            cwd=ROOT,
            check=True,
            timeout=300,
        )


if __name__ == "__main__":
    run_gvisor_test()

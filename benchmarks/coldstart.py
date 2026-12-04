#!/usr/bin/env python3
"""Time from `docker run` to the first successful response, per target.

The figure includes the time Docker itself needs to create and start a
container, which is the same for every target: compare the targets, do not
read the absolute numbers as the start-up time of the application alone.
"""
import statistics
import subprocess
import time
import urllib.request

RUNS = 7
PORT = 18899
NAME = "bench-coldstart"
TARGETS = {
    "go": ["sfgo-bench-go"],
    "php-classic": ["sfgo-bench-php"],
    "php-worker": ["-e", "FRANKENPHP_CONFIG=worker ./public/index.php", "sfgo-bench-php"],
}


def docker(*args):
    return subprocess.run(["docker", *args], capture_output=True, text=True)


def first_response(args):
    docker("rm", "-f", NAME)
    start = time.perf_counter()
    started = docker("run", "-d", "--name", NAME, "--cpuset-cpus", "0-3", "-p", f"127.0.0.1:{PORT}:80", *args)
    if started.returncode != 0:
        raise SystemExit(f"cannot start the container: {started.stderr.strip()}")
    try:
        deadline = start + 60
        while time.perf_counter() < deadline:
            try:
                with urllib.request.urlopen(f"http://127.0.0.1:{PORT}/plaintext", timeout=1) as response:
                    if response.status == 200:
                        return time.perf_counter() - start
            except OSError:
                time.sleep(0.002)
        raise SystemExit("the application did not answer within 60 s")
    finally:
        docker("rm", "-f", NAME)


for target, args in TARGETS.items():
    samples = sorted(first_response(args) for _ in range(RUNS))
    print(f"{target} median_ms={statistics.median(samples) * 1000:.0f} min_ms={samples[0] * 1000:.0f} max_ms={samples[-1] * 1000:.0f} runs={RUNS}")

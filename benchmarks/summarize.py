#!/usr/bin/env python3
"""Turn the raw oha results into Markdown tables.

For each cell the value is the median over the rounds; the spread column
gives the gap between the best and the worst round, so a noisy measurement
is visible instead of being hidden behind one number.
"""
import glob
import json
import os
import re
import statistics
import sys

results = sys.argv[1] if len(sys.argv) > 1 else "results"
TARGETS = ["go", "php-worker", "php-classic"]
LABELS = {"go": "Symfony Go", "php-worker": "Symfony PHP (worker)", "php-classic": "Symfony PHP (classique)"}
SCENARIOS = [
    ("plaintext", "Texte brut", "GET /plaintext"),
    ("json", "JSON", "GET /json"),
    ("template", "Template", "GET /hello/{name}"),
    ("database", "Base + template", "GET /posts"),
    ("validation", "Validation JSON", "POST /api/validate"),
]

cells = {}
problems = []
for path in sorted(glob.glob(os.path.join(results, "raw", "*.json"))):
    target, scenario, conc, _round = re.match(r"(.+)__(.+)__c(\d+)__r(\d+)\.json", os.path.basename(path)).groups()
    with open(path) as fh:
        data = json.load(fh)
    statuses = data.get("statusCodeDistribution", {})
    total = sum(statuses.values())
    ok = statuses.get("200", 0)
    # Requests cut off when the timer ends are not failures of the server.
    errors = {k: v for k, v in data.get("errorDistribution", {}).items() if "deadline" not in k}
    if total == 0 or ok != total or errors:
        problems.append(f"{os.path.basename(path)}: statuts={statuses} erreurs={errors}")
    cells.setdefault((target, scenario, int(conc)), []).append({
        "rps": data["summary"]["requestsPerSec"],
        "p50": data["latencyPercentiles"]["p50"] * 1000,
        "p99": data["latencyPercentiles"]["p99"] * 1000,
    })

concurrencies = sorted({key[2] for key in cells})


def median(target, scenario, conc, field):
    samples = [s[field] for s in cells.get((target, scenario, conc), [])]
    return statistics.median(samples) if samples else None


def spread(target, scenario, conc):
    samples = [s["rps"] for s in cells.get((target, scenario, conc), [])]
    if len(samples) < 2:
        return None
    return (max(samples) - min(samples)) / statistics.median(samples) * 100


def num(value, digits=0):
    if value is None:
        return "–"
    return f"{value:,.{digits}f}".replace(",", " ")


def ms(value):
    if value is None:
        return "–"
    return f"{value:.2f}" if value < 10 else f"{value:.0f}"


if problems:
    print("## Mesures invalides\n")
    print("Ces tirs contiennent des réponses autres que 200 ou des erreurs réseau : leurs chiffres ne sont pas fiables.\n")
    for p in problems:
        print(f"- {p}")
    print()

for conc in concurrencies:
    print(f"## {conc} connexion{'s' if conc > 1 else ''} simultanée{'s' if conc > 1 else ''}\n")
    print("| Scénario | Cible | Requêtes/s | Écart entre passes | p50 (ms) | p99 (ms) | Par rapport à Go |")
    print("|---|---|---:|---:|---:|---:|---:|")
    for key, label, route in SCENARIOS:
        go_rps = median("go", key, conc, "rps")
        for target in TARGETS:
            rps = median(target, key, conc, "rps")
            sp = spread(target, key, conc)
            ratio = "–"
            if rps and go_rps:
                ratio = "référence" if target == "go" else f"{go_rps / rps:.1f}× moins"
                if target != "go" and rps > go_rps:
                    ratio = f"{rps / go_rps:.1f}× plus"
            print(f"| {label} (`{route}`) | {LABELS[target]} | {num(rps)} | {'–' if sp is None else f'{sp:.0f} %'} | "
                  f"{ms(median(target, key, conc, 'p50'))} | {ms(median(target, key, conc, 'p99'))} | {ratio} |")
    print()

memory = {}
path = os.path.join(results, "memory.txt")
if os.path.exists(path):
    for line in open(path):
        target, _round, phase, value = line.split()
        m = re.match(r"([\d.]+)([KMG]i?B)", value)
        scale = {"KiB": 1 / 1024, "MiB": 1, "GiB": 1024, "kB": 1 / 1000, "MB": 1, "GB": 1000}[m.group(2)]
        memory.setdefault((target, phase), []).append(float(m.group(1)) * scale)

cold = {}
path = os.path.join(results, "coldstart.txt")
if os.path.exists(path):
    for line in open(path):
        fields = dict(f.split("=") for f in line.split()[1:])
        cold[line.split()[0]] = fields

env = {}
path = os.path.join(results, "environment.txt")
if os.path.exists(path):
    for line in open(path):
        key, _, value = line.strip().partition("=")
        env[key] = value

print("## Mémoire, démarrage, taille\n")
print("| Cible | Mémoire au repos (Mo) | Mémoire après charge (Mo) | Démarrage jusqu'à la 1re réponse (ms) | Image (Mo) |")
print("|---|---:|---:|---:|---:|")
for target in TARGETS:
    idle = memory.get((target, "idle"))
    loaded = memory.get((target, "loaded"))
    image = env.get("image_go_bytes" if target == "go" else "image_php_bytes")
    c = cold.get(target)
    print(f"| {LABELS[target]} | {num(statistics.median(idle), 1) if idle else '–'} | {num(statistics.median(loaded), 1) if loaded else '–'} | "
          f"{c['median_ms'] + ' (' + c['min_ms'] + '–' + c['max_ms'] + ')' if c else '–'} | {num(int(image) / 1e6) if image else '–'} |")
print()

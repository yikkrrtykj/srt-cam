"""Check same-runner medians for prewarmed queries and rolling refresh."""

from collections import defaultdict
from pathlib import Path
import re
from statistics import median
import sys

rows = defaultdict(list)
pattern = r"BenchmarkHistoryQualification/([a-z-]+)/(\d+)s-\d+\s+\d+\s+(\d+) ns/op"
for name, span, nanos in re.findall(pattern, Path(sys.argv[1]).read_text()):
    rows[name, int(span)].append(int(nanos) / 1_000_000)

targets = {
    ("rollup", 300): 50,
    ("rollup", 3600): 100,
    ("rollup", 86400): 500,
    ("refresh", 300): 100,
    ("refresh", 3600): 100,
    ("refresh", 86400): 100,
}
for key, threshold in targets.items():
    if len(rows[key]) < 2:
        raise SystemExit(f"{key}: missing repeated benchmark measurements")
    actual = median(rows[key])
    print(f"{key[0]} {key[1]}s median {actual:.2f} ms / {threshold} ms")
    if actual > threshold:
        raise SystemExit(f"{key}: performance target exceeded")

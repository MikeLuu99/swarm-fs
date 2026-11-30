#!/usr/bin/env python3
"""Generate a public synthetic regression dataset; no download is needed."""
import argparse
import csv
from pathlib import Path
import random

parser = argparse.ArgumentParser(description=__doc__)
parser.add_argument('output', type=Path)
args = parser.parse_args()
rng = random.Random(42)
with args.output.open('x', newline='') as output:
    writer = csv.writer(output)
    writer.writerow(['x1', 'x2', 'x3', 'target'])
    for _ in range(512):
        x1, x2, x3 = [rng.gauss(0, 1) for _ in range(3)]
        writer.writerow([x1, x2, x3, 2 + 3*x1 - 2*x2 + 0.5*x3 + rng.gauss(0, 0.05)])

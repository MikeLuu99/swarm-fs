#!/usr/bin/env python3
"""Small reproducible CPU regression example; all data paths are ordinary files."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import sys

# Avoid reserving a machine's CPU count for this small example.
os.environ.setdefault('OPENBLAS_NUM_THREADS', '1')
os.environ.setdefault('OMP_NUM_THREADS', '1')
import numpy as np


def sha256(path):
    return hashlib.sha256(path.read_bytes()).hexdigest()


def save_json(path, value):
    temporary = path.with_suffix(path.suffix + '.tmp')
    with temporary.open('w') as output:
        json.dump(value, output, indent=2)
        output.write('\n')
        output.flush()
        os.fsync(output.fileno())
    temporary.replace(path)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--data', required=True, type=Path)
    parser.add_argument('--output', required=True, type=Path)
    parser.add_argument('--epochs', default=400, type=int)
    parser.add_argument('--resume', action='store_true')
    args = parser.parse_args()
    if not 1 <= args.epochs <= 10000:
        parser.error('epochs must be between 1 and 10000')
    data_hash = sha256(args.data)
    data = np.loadtxt(args.data, delimiter=',', skiprows=1)
    if data.ndim != 2 or data.shape[0] < 20 or data.shape[1] < 2 or not np.isfinite(data).all():
        parser.error('expected finite numeric CSV features followed by one target column')
    features = np.column_stack([np.ones(len(data)), data[:, :-1]])
    target = data[:, -1]
    split = int(len(data) * 0.8)
    train_x, train_y = features[:split], target[:split]
    test_x, test_y = features[split:], target[split:]
    args.output.mkdir(parents=True, exist_ok=True)
    checkpoint = args.output / 'checkpoint.npz'
    weights = np.zeros(features.shape[1])
    previous_epochs = 0
    if args.resume:
        with np.load(checkpoint, allow_pickle=False) as saved:
            if str(saved['dataset_sha256']) != data_hash:
                raise ValueError('checkpoint belongs to a different dataset')
            weights = saved['weights'].copy()
            previous_epochs = int(saved['epochs'])
        if weights.shape != (features.shape[1],):
            raise ValueError('checkpoint feature count does not match')
    initial_mse = float(np.mean((train_x @ weights - train_y) ** 2))
    for _ in range(args.epochs):
        weights -= 0.05 * (train_x.T @ (train_x @ weights - train_y)) / len(train_y)
    predictions = test_x @ weights
    test_mse = float(np.mean((predictions - test_y) ** 2))
    r_squared = 1.0 - float(np.sum((predictions - test_y) ** 2) / np.sum((test_y - np.mean(test_y)) ** 2))
    temporary = checkpoint.with_suffix('.npz.tmp')
    with temporary.open('wb') as output:
        np.savez(output, weights=weights, epochs=previous_epochs + args.epochs,
                 dataset_sha256=np.asarray(data_hash))
        output.flush()
        os.fsync(output.fileno())
    temporary.replace(checkpoint)
    runtime_path = Path('/etc/swarm-fs/runtime.json')
    metrics = {
        'rows': len(data), 'train_rows': split, 'test_rows': len(data) - split,
        'initial_train_mse': initial_mse,
        'train_mse': float(np.mean((train_x @ weights - train_y) ** 2)),
        'test_mse': test_mse, 'test_r_squared': r_squared,
        'weights': weights.tolist(), 'epochs': previous_epochs + args.epochs,
        'resumed': args.resume, 'dataset_sha256': data_hash,
        'code_sha256': sha256(Path(__file__)), 'numpy_version': np.__version__,
        'python_version': sys.version,
        'runtime': json.loads(runtime_path.read_text()),
    }
    save_json(args.output / 'metrics.json', metrics)
    print(json.dumps(metrics))


if __name__ == '__main__':
    main()

"""Summarize complete direct/proxy/direct trials without pooling their samples."""

import json
import sys
from collections import defaultdict
from pathlib import Path
from statistics import median


def metrics(row):
    return {
        "rps": row["rps"],
        **{p + "_ms": row["latency_ms"][p] for p in ("mean", "p50", "p95", "p99")},
    }


def describe(values):
    return {"median": median(values), "min": min(values), "max": max(values)}


def summarize(path):
    pairs = defaultdict(dict)
    for line in path.read_text().splitlines():
        row = json.loads(line)
        repeat, size, concurrency, position = row["scenario"].split("/")
        group = pairs[int(size), int(concurrency), int(repeat)]
        if int(position) in group:
            raise ValueError("duplicate trial position")
        group[int(position)] = row
    cells = defaultdict(list)
    for (size, concurrency, repeat), rows in pairs.items():
        if len(rows) % 2 != 1 or any(
            rows[i]["target"] != "direct" for i in range(0, len(rows), 2)
        ):
            raise ValueError("incomplete direct brackets")
        for i in range(1, len(rows), 2) if len(rows) > 1 else [0]:
            target = rows[i]["target"]
            if i and target == "direct":
                raise ValueError("missing gateway")
            left, right = (
                metrics(rows[max(0, i - 1)]),
                metrics(rows[min(i + 1, len(rows) - 1)]),
            )
            base = {k: (v + right[k]) / 2 for k, v in left.items()}
            observed = metrics(rows[i])
            record = {"direct_" + k: v for k, v in base.items()}
            record.update(observed)
            record.update({"delta_" + k: v - base[k] for k, v in observed.items()})
            record["delta_rps_percent"] = 100 * record["delta_rps"] / base["rps"]
            record["errors"] = sum(
                rows[j]["errors"] for j in range(max(0, i - 1), min(i + 2, len(rows)))
            )
            cells[target, size, concurrency].append((repeat, record))
    results = []
    for (target, size, concurrency), runs in cells.items():
        if sorted(r for r, _ in runs) != list(range(1, 6)):
            raise ValueError("expected five paired repeats")
        results.append(
            {
                "target": target,
                "prompt_bytes": size,
                "concurrency": concurrency,
                "errors": sum(v["errors"] for _, v in runs),
                **{
                    k: describe([v[k] for _, v in runs])
                    for k in runs[0][1]
                    if k != "errors"
                },
            }
        )
    if any(
        sum(cell["target"] == target for cell in results) != 6 for target, _, _ in cells
    ):
        raise ValueError("incomplete matrix")
    path.with_suffix(".summary.json").write_text(json.dumps(results, indent=2) + "\n")


if __name__ == "__main__":
    summarize(Path(sys.argv[1]))

"""Summarize complete direct/proxy/direct trials without pooling their samples."""

import json
import sys
from collections import defaultdict
from pathlib import Path
from statistics import median


def metrics(row, extended):
    out = {
        "rps": row["rps"],
        **{p + "_ms": row["latency_ms"][p] for p in ("mean", "p50", "p95", "p99")},
    }
    if extended:
        out["p90_ms"] = row["latency_ms"]["p90"]
        if row.get("streamed_requests"):
            for p in ("p50", "p90", "p99"):
                out["ttft_" + p + "_ms"] = row["ttft_ms"][p]
    return out


def load(row):
    """Return the load values of one gateway trial. They have no baseline."""
    out = {
        "error_rate": row["error_rate"],
        "late_starts": row.get("saturated", 0),
    }
    proc = row.get("process")
    if proc:
        out.update(
            cpu_cores=proc["cpu_cores"],
            cpu_us_per_request=proc["cpu_us_per_request"],
            peak_rss_mib=proc["peak_rss_mib"],
            peak_pss_mib=proc["peak_pss_mib"],
            processes=proc["processes"],
        )
    if "cgroup" in row:
        out["cgroup_cpu_cores_including_warmup"] = row["cgroup"][
            "cpu_cores_including_warmup"
        ]
        out["cgroup_peak_memory_mib"] = row["cgroup"]["peak_memory_mib"]
    return out


def describe(values):
    return {"median": median(values), "min": min(values), "max": max(values)}


def summarize(path):
    pairs = defaultdict(dict)
    for line in path.read_text().splitlines():
        row = json.loads(line)
        repeat, *cell, position = row["scenario"].split("/")
        group = pairs["/".join(cell), int(repeat)]
        if int(position) in group:
            raise ValueError("duplicate trial position")
        group[int(position)] = row
    repeats = max(repeat for _, repeat in pairs)
    cells = defaultdict(list)
    for (cell, repeat), rows in pairs.items():
        extended = not cell.replace("/", "").isdigit()
        if len(rows) % 2 != 1 or any(
            rows[i]["target"] != "direct" for i in range(0, len(rows), 2)
        ):
            raise ValueError("incomplete direct brackets")
        for i in range(1, len(rows), 2) if len(rows) > 1 else [0]:
            target = rows[i]["target"]
            if i and target == "direct":
                raise ValueError("missing gateway")
            left, right = (
                metrics(rows[max(0, i - 1)], extended),
                metrics(rows[min(i + 1, len(rows) - 1)], extended),
            )
            base = {k: (v + right[k]) / 2 for k, v in left.items()}
            observed = metrics(rows[i], extended)
            record = {"direct_" + k: v for k, v in base.items()}
            record.update(observed)
            record.update({"delta_" + k: v - base[k] for k, v in observed.items()})
            record["delta_rps_percent"] = 100 * record["delta_rps"] / base["rps"]
            if extended:
                record.update(load(rows[i]))
            record["errors"] = sum(
                rows[j]["errors"] for j in range(max(0, i - 1), min(i + 2, len(rows)))
            )
            cells[target, cell].append((repeat, record))
    results = []
    for (target, cell), runs in cells.items():
        if sorted(r for r, _ in runs) != list(range(1, repeats + 1)):
            raise ValueError(f"expected {repeats} paired repeats")
        if cell.replace("/", "").isdigit():
            size, concurrency = map(int, cell.split("/"))
            where = {"prompt_bytes": size, "concurrency": concurrency}
        else:
            where = {"scenario": cell}
        keys = set().union(*(v.keys() for _, v in runs)) - {"errors"}
        results.append(
            {
                "target": target,
                **where,
                "errors": sum(v["errors"] for _, v in runs),
                **{
                    k: describe([v[k] for _, v in runs if k in v])
                    for k in runs[0][1]
                    if k in keys
                },
            }
        )
    per_target = defaultdict(int)
    for cell in results:
        per_target[cell["target"]] += 1
    if len(set(per_target.values())) > 1:
        raise ValueError("incomplete matrix")
    path.with_suffix(".summary.json").write_text(json.dumps(results, indent=2) + "\n")


if __name__ == "__main__":
    summarize(Path(sys.argv[1]))

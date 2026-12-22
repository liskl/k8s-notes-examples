"""Reads a Collector's log on stdin: each exporter once, whether it retries, and the error as it stands."""
import json, sys, textwrap

seen = {}
for line in sys.stdin:
    if "Exporting failed." not in line or "{" not in line:
        continue
    words = json.loads(line[line.index("{"):])
    name = words["otelcol.component.id"]
    if name not in seen:
        seen[name] = "will retry" if "Will retry" in line else "drops the data", words["error"]
for name, (then, error) in sorted(seen.items()):
    print(name, "|", then)
    print(textwrap.fill(error, 104, initial_indent="    ", subsequent_indent="    "))

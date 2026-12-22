"""One line each from 6,000 customers, as JSON for Loki's push API: push.py label|metadata > lines.json

Both ways carry the same words. "label" writes the customer among the labels, "metadata" beside the line.
"""
import json
import sys
import time

way = sys.argv[1]
now = str(time.time_ns())
app = {"service_name": "loyalty", "way": way}
ids = [f"u-{n}" for n in range(1, 6001)]
if way == "label":
    streams = [{"stream": {**app, "user_id": u}, "values": [[now, "one stamp more"]]} for u in ids]
else:
    streams = [{"stream": app, "values": [[now, "one stamp more", {"user_id": u}] for u in ids]}]
json.dump({"streams": streams}, sys.stdout)

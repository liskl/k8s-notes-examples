# Prints one OTLP message with 5,000 log records of about 1 KB each: 5 MB in one piece.
import json
records = [{"body": {"stringValue": "line %d " % n + "x" * 1000}} for n in range(5000)]
print(json.dumps({"resourceLogs": [{
    "resource": {"attributes": [{"key": "service.name", "value": {"stringValue": "till"}}]},
    "scopeLogs": [{"logRecords": records}]}]}))

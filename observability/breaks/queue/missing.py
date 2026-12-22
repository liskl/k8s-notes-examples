"""Lines such as "number 17" come in; which numbers never came? missing.py WORD [LAST] < lines"""
import collections
import sys

word = sys.argv[1]
seen = collections.Counter(int(line.split()[1]) for line in sys.stdin if line.startswith(word + " "))
last = int(sys.argv[2]) if len(sys.argv) > 2 else max(seen, default=0)
gaps, start = [], None
for n in range(1, last + 2):
    if n <= last and n not in seen:
        start = start or n
    elif start:
        gaps.append(f"{start} to {n - 1}")
        start = None
print(f"arrived {len(seen)} of {last}, missing {last - len(seen)}, twice {sum(c > 1 for c in seen.values())}")
print("gaps:", ", ".join(gaps[:6]) + (" ..." if gaps[6:] else "") if gaps else "none")

#!/usr/bin/env bash
# Rebuild the test-traceability page.
#   tools/traceability/build.sh <matrix-dir>
# <matrix-dir> holds matrix.csv, test_inventory.csv and gaps_ranked.csv from the
# feature-to-test matrix (2026-12-08: gist b5c7be935f40fc83806345f154dddc49).
# Writes ../../traceability.html (embedded in the dashboard; served at /traceability
# when the dashboard runs without -traceability-data), and
#   OUT_DATA=<file>        the page's data as one JSON file, for catalog-results
#                          traceability/data.json, which a deployed dashboard reads live;
#   OUT_STANDALONE=<file>  a standalone copy without the dashboard link.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
matrix=${1:?usage: build.sh <matrix-dir>}
tmp=$(mktemp -d); trap 'rm -rf "$tmp"' EXIT
python3 -I "$here/build_data.py" "$matrix" "$here/gaps-triage.csv" "$here/jira.json" "$tmp/data.json"
python3 -I "$here/grouping.py" "$tmp/data.json" "$tmp/grouping.json"
python3 -I - "$here/template.html" "$tmp" "$here/../../traceability.html" "${OUT_STANDALONE:-}" "${OUT_DATA:-}" <<'PY'
import json, sys
tpl, tmp, out, standalone, out_data = sys.argv[1:6]
d = json.load(open(f"{tmp}/data.json")); d["groups"] = json.load(open(f"{tmp}/grouping.json"))
if out_data:
    # One value per line, so a data update shows as a readable diff in catalog-results.
    with open(out_data, "w") as f:
        json.dump(d, f, indent=1, ensure_ascii=False)
        f.write("\n")
# The same escaping as the dashboard applies when it serves live data: no "<" at all, so
# nothing in the data can end or reopen the <script> element.
data = json.dumps(d, separators=(",", ":")).replace("<", "\\u003c")
body = open(tpl).read().replace("__DATA__", data).replace("__CONFIG__", '{"comments":false}')
head = ('<!doctype html>\n<html lang="en">\n<head>\n<meta charset="utf-8">\n'
        '<meta name="viewport" content="width=device-width,initial-scale=1,viewport-fit=cover">\n'
        '<style>body{margin:0;font:14px system-ui,sans-serif}img{max-width:100%}[hidden]{display:none!important}</style>\n</head>\n<body>\n')
back = '<a href="/" style="color:inherit">Release QA dashboard</a> · '
open(out, "w").write(head + body.replace("__BACKLINK__", back) + "\n</body>\n</html>\n")
if standalone:
    open(standalone, "w").write(body.replace("__BACKLINK__", ""))
PY
echo "wrote $(cd "$here/../.." && pwd)/traceability.html"

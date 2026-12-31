"""Prove the dashboard objects against alerts delivered by a real manager."""

import base64
import copy
import json
import os
import re
import ssl
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request
from pathlib import Path

from browser import open_wazuh_app, verify_browser
from saved_objects import inventory
from samples import BATCH_SECONDS, batches, heartbeat_sample, lines_to_send

HERE = Path(__file__).resolve().parent
PATTERN = "wazuh-alerts-*"
PATTERN_PATH = "/api/saved_objects/index-pattern/wazuh-alerts-%2A"
PORTABLE_TYPES = {"index-pattern", "search", "visualization", "dashboard"}
NUMBERS = {"byte", "short", "integer", "long", "unsigned_long", "float", "half_float", "scaled_float", "double"}
ALERT_GROUP = {"terms": {"rule.groups": ["neodesk"]}}
TIME = {"range": {"timestamp": {"gte": "now-30m", "lte": "now"}}}
SITE_SEARCH = "search/site-dashboard-check"
SAMPLE_FILE = "/var/lib/neodesk/dashboard-samples.jsonl"
# The device rows take lines only from the device audit file
DEVICE_FILE = "/var/lib/neodesk-audit/device-audit.json"
EVENT_ID = "data.neodesk.event.id"


class CheckError(Exception):
    pass


def require(ok, message):
    if not ok:
        raise CheckError(message)


class API:
    def __init__(self, base, user, password, context, **headers):
        auth = base64.b64encode(f"{user}:{password}".encode()).decode()
        self.base = base
        self.headers = {"Authorization": f"Basic {auth}", **headers}
        self.context = context

    def request(self, path, *, method="GET", body=None, expects=200):
        headers = self.headers.copy()
        if body is not None:
            body = json.dumps(body).encode()
            headers["Content-Type"] = "application/json"
        request = urllib.request.Request(self.base + path, data=body, headers=headers, method=method)
        try:
            with urllib.request.urlopen(request, context=self.context, timeout=30) as reply:
                code, payload = reply.status, reply.read()
        except urllib.error.HTTPError as error:
            code, payload = error.code, error.read()
        require(code == expects, f"{method} {path} returned {code}: {payload.decode(errors='replace')}")
        return json.loads(payload) if payload else None


def apis():
    context = ssl.create_default_context(cafile=os.environ["WAZUH_CA_FILE"])
    user = os.environ["WAZUH_INDEXER_ADMIN_USER"]
    password = os.environ["WAZUH_INDEXER_ADMIN_PASSWORD"]
    dashboard = API(os.environ["WAZUH_DASHBOARD_URL"], user, password, context,
                    **{"osd-xsrf": "true"})
    indexer = API(os.environ["WAZUH_INDEXER_URL"], user, password, context)
    return dashboard, indexer


NO_EVENT_YET = "No NeoDesk event has reached this Wazuh yet; panels show an error until the first one arrives."


def run_import(*args, expected_error=None, directory=HERE, env=os.environ, notice=None):
    """Run import.sh. With notice set, require that it says (True) or doesn't
    say (False) that no NeoDesk event has reached Wazuh yet."""
    cmd = ["bash", directory / "import.sh", "--url", env["WAZUH_DASHBOARD_URL"],
           "--user", env["WAZUH_INDEXER_ADMIN_USER"], "--cacert", env["WAZUH_CA_FILE"],
           *args]
    capture = expected_error is not None or notice is not None
    result = subprocess.run(cmd, input=env["WAZUH_INDEXER_ADMIN_PASSWORD"] + "\n", text=True,
                            check=expected_error is None, capture_output=capture, env=env)
    if expected_error is not None:
        require(result.returncode == 1 and expected_error in result.stderr,
                f"expected import.sh to report {expected_error!r}: {result.stderr}")
    if notice is not None:
        print(result.stdout, end="")
        require((NO_EVENT_YET in result.stderr) == notice,
                f"import.sh {'did not say' if notice else 'said'} that no NeoDesk event has arrived: {result.stderr!r}")


def find_objects(dashboard):
    query = urllib.parse.urlencode([("type", name) for name in sorted(PORTABLE_TYPES)])
    result = dashboard.request("/api/saved_objects/_find?per_page=1000&" + query)
    objects = result["saved_objects"]
    require(result["total"] == len(objects), "saved object inventory exceeds one page")
    return {f"{obj['type']}/{obj['id']}": obj for obj in objects}


def fetch_fields(dashboard):
    query = urllib.parse.urlencode({"pattern": PATTERN, "meta_fields": '["_id","_index","_score","_source"]'})
    return dashboard.request("/api/index_patterns/_fields_for_wildcard?" + query)["fields"]


def establish_baseline(dashboard):
    # Wazuh's health check creates its default index pattern on an
    # administrator's first visit to the Wazuh app.
    objects = find_objects(dashboard)
    if f"index-pattern/{PATTERN}" not in objects:
        attributes = {"title": PATTERN, "timeFieldName": "timestamp", "fields": json.dumps(fetch_fields(dashboard))}
        # A manually created pattern can have the correct title and a random ID.
        manual_path = "/api/saved_objects/index-pattern/site-alerts"
        dashboard.request(manual_path, method="POST", body={"attributes": attributes})
        run_import(expected_error="missing index pattern with ID wazuh-alerts-*")
        require(find_objects(dashboard).keys() == objects.keys() | {"index-pattern/site-alerts"},
                "import changed saved objects when the default pattern was missing")
        dashboard.request(manual_path, method="DELETE")
        open_wazuh_app()
    pattern = dashboard.request(PATTERN_PATH)
    require(pattern["attributes"]["title"] == PATTERN and pattern["attributes"]["timeFieldName"] == "timestamp",
            "the existing alerts index pattern has an unexpected title or time field")
    formats = {"rule.level": {"id": "number", "params": {"pattern": "0,0"}}}
    dashboard.request(PATTERN_PATH, method="PUT", body={
        "version": pattern["version"], "attributes": {"fieldFormatMap": json.dumps(formats)},
    })
    dashboard.request("/api/saved_objects/" + SITE_SEARCH, method="POST", body={"attributes": {
        "title": "Site-owned saved search", "description": "Dashboard check fixture",
        "kibanaSavedObjectMeta": {"searchSourceJSON": '{"query":{"language":"kuery","query":""},"filter":[]}'},
    }})
    return find_objects(dashboard), formats


def wait_for_logcollector(manager):
    for path in (SAMPLE_FILE, DEVICE_FILE):
        marker = f"Analyzing file: '{path}'"
        subprocess.run(["docker", "exec", manager, "bash", "-ec",
                        'for ((i=0;i<60;i++)); do grep -Fq -- "$1" /var/ossec/logs/ossec.log && exit 0; sleep 1; done; exit 1',
                        "wait-logcollector", marker], check=True)

def send_samples(manager, rows):
    device = [r for r in rows if r[0]["neodesk"]["event"].get("origin") == "device"]
    for path, part in ((SAMPLE_FILE, [r for r in rows if r not in device]), (DEVICE_FILE, device)):
        if part:
            subprocess.run(["docker", "exec", "-i", manager, "sh", "-c", 'cat >> "$1"', "append", path],
                           input="".join(lines_to_send(part)), text=True, check=True)


def wait_for_alerts(rows, read):
    expected = {value(sample, EVENT_ID): sample["rule"]["id"] for _, sample in rows}
    deadline = time.monotonic() + 120
    while True:
        hits = read(expected)
        found = {value(hit, EVENT_ID): value(hit, "rule.id") for hit in hits}
        missing = expected.keys() - found.keys()
        if not missing:
            break
        if time.monotonic() > deadline:
            raise CheckError(f"missing {len(missing)} sample IDs: {sorted(missing)[:20]}")
        time.sleep(0.5)
    for key, rule in expected.items():
        require(found[key] == rule, f"sample {key} reached rule {found[key]}, expected {rule}")
    return hits


def wait_for_indexed_samples(indexer, rows):
    def indexed_alerts(expected):
        result = indexer.request(f"/{PATTERN}/_search", method="POST", body={
            "size": len(expected) + 1, "query": ALERT_GROUP, "_source": [EVENT_ID, "rule.id", "timestamp"],
            "sort": [{"timestamp": "asc"}],
        })
        require(result["_shards"]["failed"] == 0, "shard failures while waiting for sample alerts")
        return [hit["_source"] for hit in result["hits"]["hits"]]

    hits = wait_for_alerts(rows, indexed_alerts)
    require(len(hits) == len(rows), f"expected {len(rows)} sample alerts, found {len(hits)}")
    print(f"  {len(hits)} sample alerts reached the indexer through the manager", flush=True)
    return hits


def wait_for_samples(manager, indexer, pack, heartbeat):
    def manager_alerts(expected):
        # Wait for each wave at analysisd before sending the next one.
        # Filebeat can publish a whole batch together later. A wave can
        # span the day change, when analysisd moves alerts.json to the new
        # day's file and monitord compresses the old one: the two newest
        # daily files hold it.
        output = subprocess.check_output(["docker", "exec", manager, "sh", "-c", """
            for f in $(ls -tr /var/ossec/logs/alerts/*/*/ossec-alerts-*.json* | tail -n 2); do
                case "$f" in *.gz) zcat "$f" | tail -n 2000 ;; *) tail -n 2000 "$f" ;; esac
                echo
            done"""])
        alerts = []
        for line in output.split(b"\n"):
            try:
                alert = json.loads(line)
            except ValueError:
                continue  # the manager can be halfway through writing the last line
            if value(alert, EVENT_ID) in expected:
                alerts.append(alert)
        return alerts

    rows = []
    for i, (regular, waves) in enumerate(batches(pack)):
        if i:
            time.sleep(max(0, BATCH_SECONDS - (time.monotonic() - started)))
        started = time.monotonic()
        for step, wave in enumerate(waves):
            # Spread the ordinary events across the same batch so the
            # time charts include activity between correlation alerts.
            send_samples(manager, regular[step::len(waves)] + wave)
            wait_for_alerts(wave, manager_alerts)
            rows.extend(wave)
        rows.extend(regular)
        print(f"  manager processed sample batch {i + 1}", flush=True)

    hits = wait_for_indexed_samples(indexer, [heartbeat, *rows])
    return rows, hits[1]["timestamp"], hits[-1]["timestamp"]


def value(document, path):
    for part in path.split("."):
        if not isinstance(document, dict):
            return None
        document = document.get(part)
    return document


def field_types(mappings):
    def flatten(mapping, prefix, fields):
        for name, spec in mapping.items():
            field = prefix + name
            if "type" in spec:
                fields.setdefault(field, set()).add(spec["type"])
            flatten(spec.get("properties", {}), field + ".", fields)
            flatten(spec.get("fields", {}), field + ".", fields)

    types = {}
    for entry in mappings.values():
        flatten(entry["mappings"].get("properties", {}), "", types)
    return types


def field_type(field):
    if field == "timestamp":
        return {"date"}
    if field == "rule.level":
        return NUMBERS
    return {"keyword"}


def check_mapped(field, expected, types):
    actual = types.get(field)
    require(actual is not None, f"{field} is absent from the alerts mapping")
    require(actual <= expected, f"{field} maps to {', '.join(sorted(actual))}, expected {', '.join(sorted(expected))}")


def check_field(field, expected, types, cached):
    check_mapped(field, expected, types)
    require(field in cached, f"{field} is absent from the refreshed index pattern")
    record = cached[field]
    require(record["searchable"], f"{field} is not searchable in the index pattern")
    require(record["aggregatable"], f"{field} is not aggregatable in the index pattern")


def filter_matches(clause, doc):
    kind, term = next(iter(clause.items()))
    if kind == "bool":
        return (all(filter_matches(child, doc) for child in term.get("filter", []))
                and not any(filter_matches(child, doc) for child in term.get("must_not", []))
                and sum(filter_matches(child, doc) for child in term.get("should", []))
                >= term.get("minimum_should_match", 0))
    if kind == "exists":
        return value(doc, term["field"]) is not None
    field, test = next(iter(term.items()))
    data = value(doc, field)
    if kind == "range":
        # The live date window is supplied separately and every sample is fresh.
        return field == "timestamp" or (data is not None and data >= test["gte"])
    require(kind == "terms", f"unsupported filter {kind}")
    if isinstance(data, list):
        return any(item in test for item in data)
    return data in test


def verify_filter(clause, types, cached):
    kind, term = next(iter(clause.items()))
    if kind == "bool":
        filters = [key for key in ("filter", "must_not", "should") if term.get(key)]
        require(len(filters) == 1, "expected one nonempty Boolean filter")
        operator = filters[0]
        expected = {operator}
        if operator == "should":
            expected.add("minimum_should_match")
            require(term.get("minimum_should_match") == 1, "expected at least one alternative")
        require(term.keys() == expected, "unexpected keys on Boolean filter")
        for child in term[operator]:
            verify_filter(child, types, cached)
    elif kind == "exists":
        check_field(term["field"], field_type(term["field"]), types, cached)
    else:
        require(kind in {"terms", "range"}, f"unsupported filter {kind}")
        field = next(iter(term))
        if kind == "range":
            require(field in {"timestamp", "rule.level"}, f"range on unsupported field {field}")
        check_field(field, field_type(field), types, cached)


def source_filters(obj):
    raw = json.loads(obj["attributes"]["kibanaSavedObjectMeta"]["searchSourceJSON"])
    require(raw["query"] == {"language": "kuery", "query": ""}, "unsupported search source query")
    refs = {ref["name"]: ref for ref in obj["references"]}
    require(refs[raw["indexRefName"]]["type"] == "index-pattern" and refs[raw["indexRefName"]]["id"] == PATTERN,
            f"search source must reference {PATTERN}")
    for item in raw["filter"]:
        meta = item["meta"]
        require(not meta["disabled"] and not meta["negate"] and refs[meta["indexRefName"]]["id"] == PATTERN,
                "expected an enabled, positive filter on the alerts index pattern")
    return [item["query"] for item in raw["filter"]]


def verify_correlation_scope(objects):
    signin = "NeoDesk: Many failed sign-ins from one address"
    removal = "NeoDesk: Many devices deleted or banned by one account (a bulk delete counts once)"
    examples = (
        ("current sign-in with a site description", ["neodesk", "neodesk_correlation", "neodesk_signin"], "Site rule", True, True),
        ("current non-sign-in correlation", ["neodesk", "neodesk_correlation", "neodesk_device"], "Site rule", True, False),
        ("legacy sign-in", ["neodesk", "neodesk_signin"], signin, True, True),
        ("legacy device removal", ["neodesk", "neodesk_device"], removal, True, False),
        ("routine sign-in", ["neodesk", "neodesk_signin"], "Successful sign-in", False, False),
        ("another product", ["neodesk_correlation", "neodesk_signin"], signin, False, False),
    )
    for panel in ("correlation-alerts", "latest-correlation-alerts", "brute-force-alerts", "latest-brute-force-alerts"):
        filters = source_filters(objects[f"visualization/neodesk-{panel}"])
        for name, groups, description, overview, brute_force in examples:
            doc = {"rule": {"groups": groups, "description": description}}
            matched = all(filter_matches(clause, doc) for clause in filters)
            want = brute_force if "brute-force" in panel else overview
            require(matched == want, f"{panel}: {name} matched {matched}, expected {want}")


def visual_query(obj, filters, body, types, cached):
    vis = json.loads(obj["attributes"]["visState"])
    if vis["type"] == "vega":
        # Reuse the actual Vega query with empty dashboard context and the
        # same manager timestamp window as the other panels.
        data = json.loads(vis["params"]["spec"])["data"]
        url = (data if isinstance(data, dict) else data[0])["url"]
        require(url["index"] == PATTERN, "Vega panel points at a different index")
        body = url["body"]
        condition = body["query"]["bool"]
        require(condition.pop("must") == ["%dashboard_context-must_clause%"] and
                condition.pop("must_not") == ["%dashboard_context-must_not_clause%"], "invalid Vega dashboard context")
        context, date, *clauses = condition["filter"]
        require(context == "%dashboard_context-filter_clause%" and
                date == {"range": {"timestamp": {"%timefilter%": True}}} and clauses == filters,
                "Vega query differs from its panel filters")
        condition["filter"] = [*clauses, TIME]
        if "hours" in body["aggs"]:
            field = body["aggs"]["hours"]["date_histogram"]["field"]
            check_field(field, {"date"}, types, cached)
            return body, []
        # A Vega table reads its fields from the mapping and needs none of
        # them in the saved index pattern.
        rows = body["aggs"]["rows"]
        field = rows["terms"]["field"]
        check_mapped(field, {"keyword"}, types)
        for name in rows.get("aggs", {}).get("latest", {}).get("top_hits", {}).get("docvalue_fields", []):
            check_mapped(name, field_type(name), types)
        return body, [field]

    require(vis["type"] in {"histogram", "table"}, f"unsupported visualization type {vis['type']}")
    buckets = []
    metric = {}
    fields = []
    for agg in vis["aggs"]:
        require(agg["enabled"], "found a disabled aggregation")
        kind, params = agg["type"], agg["params"]
        if kind == "count":
            continue
        if kind == "filters":
            named = {}
            for entry in params["filters"]:
                query = entry["input"]
                require(query["language"] == "lucene", "expected a Lucene legend filter")
                field, term = query["query"].split(":", 1)
                if field.startswith("NOT "):
                    field = field.removeprefix("NOT ")
                    check_field(field, {"keyword"}, types, cached)
                    quoted = re.findall(r'"(?:[^"\\]|\\.)*"', term)
                    require(quoted and term == "(" + " OR ".join(quoted) + ")", "unsupported Lucene exclusion")
                    named[entry["label"]] = {"bool": {"must_not": {"terms": {field: [json.loads(item) for item in quoted]}}}}
                    continue
                check_field(field, {"keyword"}, types, cached)
                named[entry["label"]] = {"term": {field: json.loads(term)}}
            buckets.append((agg["id"], kind, {"filters": named}))
            continue
        field = params["field"]
        spec = {"field": field}
        if kind == "terms":
            check_field(field, field_type(field), types, cached)
            order_by, order = {
                "rule.level": ("_key", "desc"), "data.neodesk.event.id": ("time", "desc"),
            }.get(field, ("1", "desc"))
            require((params["orderBy"], params["order"]) == (order_by, order), "unexpected terms sorting")
            spec.update(size=params["size"], order={"_count" if order_by == "1" else order_by: order})
        elif kind == "date_histogram":
            check_field(field, {"date"}, types, cached)
            require(params["interval"] == "auto", "expected an automatic date histogram")
            spec.update(fixed_interval="1m", min_doc_count=params["min_doc_count"])
        elif kind == "max":
            check_field(field, {"date"}, types, cached)
            metric[agg["id"]] = {kind: spec}
            continue
        elif kind == "top_hits":
            check_field(field, field_type(field), types, cached)
            sort_field = params["sortField"]
            check_field(sort_field, {"date"}, types, cached)
            require(params["aggregate"] == "concat" and params["size"] == 1, "expected one string value per top hit")
            metric[agg["id"]] = {kind: {
                "_source": field, "size": params["size"], "sort": [{sort_field: {"order": params["sortOrder"]}}],
                "docvalue_fields": [{"field": field}],
            }}
            continue
        else:
            raise CheckError(f"unsupported aggregation {kind}")
        buckets.append((agg["id"], kind, spec))
        if field != "timestamp":
            fields.append(field)
    for agg_id, kind, spec in reversed(buckets):
        nested = {kind: spec}
        if metric:
            nested["aggs"] = metric
        metric = {agg_id: nested}
    if metric:
        body["aggs"] = metric
    return body, fields


def panel_query(obj, types, cached):
    filters = source_filters(obj)
    require(ALERT_GROUP in filters, "missing the NeoDesk rule group filter")
    for clause in [*filters, TIME]:
        verify_filter(clause, types, cached)
    body = {"size": 0, "query": {"bool": {"filter": [*filters, TIME]}}}
    body, fields = visual_query(obj, filters, body, types, cached)
    return body, filters, fields


def populated(results):
    for cell in results.values():
        if "hits" in cell and cell["hits"]["hits"]:
            return True
        buckets = cell.get("buckets", [])
        for bucket in buckets.values() if isinstance(buckets, dict) else buckets:
            if bucket["doc_count"] > 0 and populated({
                key: value for key, value in bucket.items() if isinstance(value, dict)
            }):
                return True
    return not results


def validate_panels(indexer, imported, rows, refreshed):
    types = field_types(indexer.request(f"/{PATTERN}/_mapping"))
    cached = {field["name"]: field for field in refreshed}
    panels = set()
    for obj in imported.values():
        if obj["type"] != "dashboard":
            continue
        layout = json.loads(obj["attributes"]["panelsJSON"])
        refs = {ref["name"]: ref for ref in obj["references"]}
        for panel in layout:
            require(re.fullmatch(r"\d+\.\d+\.\d+", panel.get("version", "")),
                    f"{obj['id']}: panel {panel['panelIndex']} has no version for the dashboard's browser migration")
            ref = refs[panel["panelRefName"]]
            panels.add(f"{ref['type']}/{ref['id']}")
    require(panels == {key for key, obj in imported.items() if obj["type"] != "dashboard"},
            "dashboards and imported panel references do not agree")
    for key in sorted(panels):
        try:
            body, filters, fields = panel_query(imported[key], types, cached)
            matches = [sample for _, sample in rows if all(filter_matches(f, sample) for f in filters)]
            body["track_total_hits"] = True
            response = indexer.request(f"/{PATTERN}/_search", method="POST", body=body)
            require(response["_shards"]["successful"] > 0 and response["_shards"]["failed"] == 0
                    and not response["timed_out"], "search failed or timed out")
            hits = response["hits"]["total"]["value"]
            require(hits > 0, "query returned no sample alerts")
            require(hits == len(matches), f"query returned {hits} alerts, expected {len(matches)}")
            if any(all(value(sample, field) is not None for field in fields) for sample in matches):
                require(populated(response.get("aggregations", {})), "search found sample alerts but no aggregation values")
            print(f"  {key}: {hits} hits, no shard failures")
        except (CheckError, KeyError) as error:
            raise CheckError(f"{key}: {error}") from error

    panel = imported["visualization/neodesk-top-rules"]
    for field in ("data.neodesk.event.renamed_field", "full_log"):
        broken = copy.deepcopy(panel)
        vis = json.loads(broken["attributes"]["visState"])
        terms_agg = next(agg for agg in vis["aggs"] if agg["type"] == "terms")
        terms_agg["params"]["field"] = field
        broken["attributes"]["visState"] = json.dumps(vis)
        try:
            panel_query(broken, types, cached)
        except CheckError as error:
            require(str(error).startswith(field), f"unexpected fault diagnostic: {error}")
            print(f"  rejected terms field in {panel['id']}: {error}")
        else:
            raise CheckError(f"accepted broken terms field {field}")


def check_broken_ndjson(ndjson):
    with tempfile.TemporaryDirectory() as temp:
        path = Path(temp) / ndjson.name
        path.write_text(ndjson.read_text(encoding="utf-8") + "{\n", encoding="utf-8")
        try:
            inventory(path)
        except ValueError as error:
            require("Expecting property name" in str(error), f"unexpected NDJSON diagnostic: {error}")
            print(f"  rejected broken NDJSON: {error}")
        else:
            raise CheckError("accepted broken NDJSON")


def pattern_fields_after_health_check(dashboard):
    before = dashboard.request(PATTERN_PATH)["version"]
    open_wazuh_app()
    pattern = dashboard.request(PATTERN_PATH)
    require(pattern["version"] != before, "opening the Wazuh app did not refresh the alerts index pattern")
    names = {field["name"] for field in json.loads(pattern["attributes"]["fields"])}
    print(f"  the Wazuh app's health check left {sum(n.startswith('data.neodesk.') for n in names)} NeoDesk fields"
          " in the index pattern", flush=True)
    return names


def remove_with_windows_python():
    # A Store alias can be found on PATH without executing Python. Simulate
    # that and native Windows Python's CRLF output when falling back to python.
    with tempfile.TemporaryDirectory() as temp:
        stub = Path(temp) / "python3"
        stub.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        python = Path(temp) / "python"
        python.write_text('#!/bin/bash\nset -euo pipefail\n"$WZ_DASH_TEST_PYTHON" "$@" | sed $\'s/$/\\r/\'\n',
                          encoding="utf-8")
        for path in (stub, python):
            path.chmod(0o700)
        run_import("--remove", env={**os.environ, "PATH": temp + os.pathsep + os.environ["PATH"],
                                    "WZ_DASH_TEST_PYTHON": sys.executable})


def main():
    manager = sys.argv[1]
    dashboard, indexer = apis()
    ndjson = HERE / "neodesk-dashboards.ndjson"
    expected = inventory(ndjson)
    status = dashboard.request("/api/status")
    print(f"  Wazuh {os.environ['WAZUH_VERSION']} reports OpenSearch Dashboards {status['version']['number']}", flush=True)

    baseline, formats = establish_baseline(dashboard)
    cached_before = baseline[f"index-pattern/{PATTERN}"]
    require(cached_before["attributes"].get("fields") and "data.neodesk." not in cached_before["attributes"]["fields"],
            "expected the existing cached field list to predate NeoDesk alerts")
    pack = Path(sys.argv[2])
    wait_for_logcollector(manager)
    previous = os.environ.get("WZ_DASH_PREVIOUS")
    if previous:
        older = Path(previous)
        old_file = older / ndjson.name
        if old_file.is_file():
            old_objects = inventory(old_file)
            run_import(directory=older)
            require(find_objects(dashboard).keys() == baseline.keys() | old_objects.keys(),
                    "could not seed the previous dashboards from main")
            print(f"  seeded {len(old_objects)} previous saved objects from main")
    run_import(notice=True)
    first = find_objects(dashboard)
    require(first.keys() == baseline.keys() | expected.keys(), "import did not leave exactly the current dashboards and site objects")
    require(first[f"index-pattern/{PATTERN}"]["version"] == cached_before["version"], "the import changed the index pattern")
    run_import()
    second = find_objects(dashboard)
    require(second.keys() == first.keys(), "second import changed the set of object IDs")
    for key in expected:
        require(second[key]["version"] != first[key]["version"], f"second import did not update {key}")
    require(second[SITE_SEARCH]["version"] == baseline[SITE_SEARCH]["version"],
            "dashboard import changed a site-owned saved search")
    require(second[f"index-pattern/{PATTERN}"]["version"] == first[f"index-pattern/{PATTERN}"]["version"],
            "second import rewrote the populated index pattern")
    print(f"  both imports confirmed every object; the second updated all {len(expected)} IDs")

    # A manager that has only seen the connection's heartbeat, and an
    # administrator who opened the Wazuh app once after the import: its
    # health check rebuilds the saved field list from the index mapping.
    heartbeat = heartbeat_sample(pack)
    send_samples(manager, [heartbeat])
    [alert] = wait_for_indexed_samples(indexer, [heartbeat])
    require("data.neodesk.session.unattended" not in field_types(indexer.request(f"/{PATTERN}/_mapping")),
            "the heartbeat scenario already has a session field in its index mapping")
    fields = pattern_fields_after_health_check(dashboard)
    require("data.neodesk.event.type" in fields and "data.neodesk.session.unattended" not in fields,
            "the Wazuh app's health check did not rebuild the field list from the heartbeat's mapping")
    verify_browser({key: second[key] for key in expected}, dashboard, alert["timestamp"], alert["timestamp"],
                   heartbeat_instance=heartbeat[0]["neodesk"]["server"]["instance"])

    rows, start, end = wait_for_samples(manager, indexer, pack, heartbeat)

    # Opening the Wazuh app again picks up the fields the samples mapped.
    pattern_fields_after_health_check(dashboard)
    refreshed = json.loads(dashboard.request(PATTERN_PATH)["attributes"]["fields"])
    require(any(field["name"] == "data.neodesk.session.unattended" for field in refreshed),
            "the Wazuh app's health check did not add the sample fields to the index pattern")
    # The health check adds Wazuh's own formats and keeps the site's.
    checked_formats = json.loads(dashboard.request(PATTERN_PATH)["attributes"].get("fieldFormatMap") or "{}")
    # It saves each format again with the page's parsedUrl among the params.
    def without_page(spec):
        return {**spec, "params": {k: v for k, v in spec.get("params", {}).items() if k != "parsedUrl"}}
    require(all(without_page(checked_formats.get(field, {})) == without_page(spec) for field, spec in formats.items()),
            "the Wazuh app's health check dropped a field format of the site")
    run_import("--link-format", notice=False)
    pattern = dashboard.request(PATTERN_PATH)
    updated_formats = json.loads(pattern["attributes"]["fieldFormatMap"])
    link_format = updated_formats.pop("data.neodesk.link")
    require(updated_formats == checked_formats and link_format["id"] == "url"
            and link_format["params"]["urlTemplate"] == link_format["params"]["labelTemplate"] == "{{rawValue}}", "the optional link format changed another format")
    require(json.loads(pattern["attributes"]["fields"]) == refreshed, "the optional link format changed the field list")
    print("  the health check found the NeoDesk fields; setting the link format preserved the site's other format")

    imported = {key: dashboard.request("/api/saved_objects/" + key) for key in expected}
    verify_correlation_scope(imported)
    validate_panels(indexer, imported, [heartbeat, *rows], refreshed)
    check_broken_ndjson(ndjson)
    alert = indexer.request(f"/{PATTERN}/_search", method="POST", body={
        "size": 1, "query": ALERT_GROUP, "_source": ["id", "timestamp", "manager.name"], "sort": [{"timestamp": "asc"}],
    })["hits"]["hits"][0]["_source"]
    verify_browser(imported, dashboard, start, end, alert=alert)

    # Updating changes the recent panels from search to visualization.
    # Older saved searches can still be in the tenant when removing the pack.
    dashboard.request("/api/saved_objects/search/neodesk-latest-events", method="POST", body={"attributes": {
        "title": "Latest events from the previous pack",
    }})
    before_remove = find_objects(dashboard)
    remove_with_windows_python()
    after_remove = find_objects(dashboard)
    require(after_remove.keys() == baseline.keys(), "removal changed the set of site objects")
    require(all(after_remove[key]["version"] == before_remove[key]["version"] for key in after_remove),
            "removal changed a site object")
    print(f"  removed {len(expected)} NeoDesk objects and preserved every other object in the tenant")
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (CheckError, OSError, ValueError, KeyError, RuntimeError, subprocess.CalledProcessError) as error:
        print(f"dashboard check: {error}", file=sys.stderr)
        sys.exit(1)

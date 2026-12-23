"""Check the saved objects in both OpenSearch Dashboards themes."""

import json
import os
import re
from datetime import datetime, timedelta, timezone
from pathlib import Path
from urllib.parse import quote

from playwright.sync_api import Error, expect, sync_playwright

from samples import INSTALLATIONS


VIEWPORT_WIDTH = 1680
OTHER_WIDTHS = (1600, 1920)
PANEL_ERROR = ('[data-error], [data-test-subj="embeddableStackError"], .euiCallOut--danger, '
               '.vgaVis__message--err, .vgaVis__message--warn')


PANELS_READY = """({panels, errorSelector}) => {
    const tiles = [...document.querySelectorAll('[data-test-subj="embeddablePanel"]')];
    return tiles.length === panels.length && tiles.every(tile => {
        if (tile.querySelector(errorSelector)) {
            return true;
        }
        if (!tile.querySelector('[data-render-complete="true"]')) {
            return false;
        }
        // The expression wrapper can finish before React mounts the grid cells.
        const title = tile.querySelector('.embPanel__titleText')?.textContent.trim();
        const panel = panels.find(panel => panel.title === title);
        if (panel?.kind === 'vegatable') {
            return !!tile.querySelector('.vgaVis__view g.no-results text, .vgaVis__view g.header-0 text');
        }
        return !['table', 'search'].includes(panel?.kind) ||
            !!tile.querySelector('[role="gridcell"], tbody tr, .visError');
    });
}"""

CHECK_PANELS = r"""({panels, errorSelector, heartbeatOnly}) => {
    const tiles = [...document.querySelectorAll('[data-test-subj="embeddablePanel"]')];
    const problems = [];
    const rgb = color => (color.match(/[\d.]+/g) || []).slice(0, 3).map(Number);
    const luminance = color => rgb(color).map(channel => {
        const c = channel / 255;
        return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    }).reduce((sum, channel, i) => sum + channel * [0.2126, 0.7152, 0.0722][i], 0);
    const contrast = (a, b) => (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05);
    const visible = el => el.getBoundingClientRect().width > 0 && el.getBoundingClientRect().height > 0;
    const outside = (item, container) => {
        const a = item.getBoundingClientRect();
        const b = container.getBoundingClientRect();
        return a.left < b.left - 2 || a.right > b.right + 2 ||
               a.top < b.top - 2 || a.bottom > b.bottom + 2;
    };
    const clips = el => el.scrollWidth > el.clientWidth + 2 || el.scrollHeight > el.clientHeight + 2;
    const seen = new Set();
    for (const tile of tiles) {
        const title = tile.querySelector('.embPanel__titleText')?.textContent.trim();
        const error = tile.querySelector(errorSelector);
        if (error) {
            problems.push((title || 'Untitled panel') + ': ' + (error.textContent.trim() || tile.textContent.trim()));
            continue;
        }
        const panel = panels.find(panel => panel.title === title);
        if (!panel || seen.has(title)) {
            problems.push('unexpected panel title: ' + title);
            continue;
        }
        seen.add(title);
        const fail = message => problems.push(`${title}: ${message}`);
        if (panel.kind === 'vegatable') {
            const texts = selector => [...tile.querySelectorAll('.vgaVis__view ' + selector)];
            const empty = texts('g.no-results text').map(el => el.textContent.trim());
            if (heartbeatOnly && !panel.hasHeartbeat) {
                if (empty.join() !== 'No results found') {
                    fail('expected No results found');
                }
                continue;
            }
            const headings = panel.columns.map((_, i) => texts(`g.header-${i} text`).map(el => el.textContent.trim()).join());
            if (JSON.stringify(headings) !== JSON.stringify(panel.columns)) {
                fail('expected columns ' + panel.columns.join(', ') + ', found ' + headings.join(', '));
            }
            const view = tile.querySelector('.vgaVis__view');
            const columns = panel.columns.map((_, i) => texts(`g.cell-${i} text`));
            if (!columns[0]?.length) {
                fail('table has no data rows');
                continue;
            }
            const background = luminance(getComputedStyle(tile).backgroundColor);
            if (texts('text').some(el => contrast(background, luminance(getComputedStyle(el).fill)) < 4.5)) {
                fail('text has low contrast against the panel');
            }
            panel.columns.forEach((label, i) => {
                if (!panel.checkedColumns.includes(label)) {
                    return;
                }
                const cut = columns[i].find(el => el.textContent.endsWith('\u2026'));
                if (cut) {
                    fail(label + ' cell clips ' + cut.textContent);
                }
                if (label === 'Alert time' &&
                    columns[i].some(el => !/^[A-Z][a-z]{2} \d{1,2}, \d{4} @ \d{2}:\d{2}:\d{2}\.\d{3}$/.test(el.textContent))) {
                    fail('Alert time is missing a timestamp in the default format');
                }
            });
            const console = panel.columns.indexOf('Console');
            if (console >= 0 && !heartbeatOnly && !columns[console].some(el => el.textContent.startsWith('https://'))) {
                fail('recent table has no console links');
            }
            if ([...view.querySelectorAll('text')].some(el => outside(el, view))) {
                fail('table overflows its panel');
            }
            continue;
        }
        if (heartbeatOnly && !panel.hasHeartbeat) {
            if (panel.kind === 'vega') {
                if (tile.querySelector('.mark-rect.role-mark path, .mark-rect.role-mark rect')) {
                    fail('hour chart has bars without session starts');
                }
            } else if (!tile.querySelector('.visError')?.textContent.includes('No results found')) {
                fail('expected No results found');
            }
            continue;
        }
        const background = luminance(getComputedStyle(tile).backgroundColor);
        const labels = [...tile.querySelectorAll(
            '.embPanel__titleText, .axis-title text, .vgaVis__view svg text, [role="columnheader"]'
        )].filter(el => visible(el) && el.textContent.trim());
        if (labels.some(el => {
            const style = getComputedStyle(el);
            const color = el instanceof SVGElement ? style.fill : style.color;
            return contrast(background, luminance(color)) < 3;
        })) {
            fail('text has low contrast against the panel');
        }
        const legend = tile.querySelector('.visLegend__list');
        if (panel.legend && (!legend || !visible(legend))) {
            fail('legend is missing');
        }
        if (legend) {
            const labels = [...legend.querySelectorAll('.visLegend__button, .eui-textTruncate')].filter(visible);
            if (clips(legend) || outside(legend, tile) ||
                labels.some(el => el.scrollWidth > el.clientWidth || outside(el, legend))) {
                fail('legend overflows its panel or clips a label');
            }
        }
        const isTable = ['table', 'search'].includes(panel.kind);
        if (!isTable) {
            const marks = [...tile.querySelectorAll(
                'rect[data-label], .mark-rect.role-mark path, .mark-rect.role-mark rect'
            )].filter(visible);
            if (!marks.length) {
                fail('chart has no data marks');
            } else if (!heartbeatOnly && panel.kind === 'histogram' &&
                       new Set(marks.map(el => el.getBoundingClientRect().x)).size < 2) {
                fail('time chart has fewer than two populated intervals');
            }
            const faint = new Map();
            for (const mark of marks) {
                const fill = getComputedStyle(mark).fill;
                const series = mark.getAttribute('data-label') || 'bars';
                const ratio = contrast(background, luminance(fill));
                if (ratio < 3) {
                    faint.set(series, ratio.toFixed(2));
                }
            }
            if (faint.size) {
                fail('bar contrast below 3:1 for ' + [...faint].map(([series, ratio]) => `${series} (${ratio}:1)`).join(', '));
            }
            continue;
        }
        const grid = tile.querySelector('.euiDataGrid, table');
        const headers = grid ? [...grid.querySelectorAll('[role="columnheader"], th')] : [];
        const rows = grid ? [...grid.querySelectorAll('[role="gridcell"], tbody tr')].filter(visible) : [];
        if (!rows.length) {
            fail('table has no data rows');
            continue;
        }
        const headings = headers.map(el => el.textContent.trim());
        if (JSON.stringify(headings) !== JSON.stringify(panel.columns)) {
            fail('expected columns ' + panel.columns.join(', ') + ', found ' + headings.join(', '));
        }
        const header = [...grid.querySelectorAll('.euiDataGridHeaderCell__content')];
        if (header.some(el => el.scrollWidth > el.clientWidth + 2)) {
            fail('table clips a column label');
        }
        for (const heading of headers.filter(el => panel.checkedColumns.includes(el.textContent.trim()))) {
            const left = heading.getBoundingClientRect().left;
            const cells = rows.filter(el => Math.abs(el.getBoundingClientRect().left - left) < 2);
            if (!cells.length) {
                fail('could not check cells in ' + heading.textContent.trim());
                continue;
            }
            const cellText = cell => (cell.querySelector('.euiDataGridRowCell__truncate > div') || cell).textContent.trim();
            if (heading.textContent.trim() === 'Alert time' &&
                cells.some(cell => !/^[A-Z][a-z]{2} \d{1,2}, \d{4} @ \d{2}:\d{2}:\d{2}\.\d{3}$/.test(cellText(cell)))) {
                fail('Alert time is missing a timestamp in the default format');
            }
            const clipped = cells.find(cell => {
                const text = cell.querySelector('.euiDataGridRowCell__truncate');
                return [cell, text, text?.firstElementChild].some(el => el && el.scrollWidth > el.clientWidth + 2);
            });
            if (clipped) {
                fail(heading.textContent.trim() + ' cell clips ' + cellText(clipped));
            }
        }
        const scroll = grid.querySelector('.euiDataGrid__verticalScroll');
        if (outside(grid, tile) || (scroll && clips(scroll)) || rows.some(el => outside(el, scroll || tile))) {
            fail('table overflows its panel');
        }
        const body = scroll || tile.querySelector('.embPanel__content') || tile;
        const bounds = rows.map(row => row.getBoundingClientRect());
        const rowHeight = Math.max(...bounds.map(rect => rect.bottom)) - Math.min(...bounds.map(rect => rect.top));
        const firstRow = Math.min(...bounds.map(rect => rect.top));
        const available = body.getBoundingClientRect().bottom - firstRow;
        if (!heartbeatOnly && available > 0 && rowHeight / available < 0.67) {
            fail(`table rows fill only ${Math.round(100 * rowHeight / available)}% of their space`);
        }
    }
    return problems;
}"""


def open_wazuh_app():
    """Sign in and open the Wazuh app's home page once, as an administrator
    does, so that its health check runs."""
    base = os.environ["WAZUH_DASHBOARD_URL"]
    # The health check creates the pattern (POST) or refreshes its fields (PUT).
    refreshed = re.compile(r"/api/saved_objects/index-pattern/wazuh-alerts-(\*|%2A)(\?.*)?$")
    for attempt in (1, 2):
        with sync_playwright() as playwright, playwright.chromium.launch() as browser:
            context = browser.new_context(ignore_https_errors=True, viewport={"width": VIEWPORT_WIDTH, "height": 1200})
            page = context.new_page()
            done = []
            page.on("response", lambda r: done.append(r) if (
                r.request.method == "PUT" and refreshed.search(r.url) and r.ok) else None)
            try:
                # The same session cookie as the login page sets.
                login = context.request.post(base + "/auth/login", headers={"osd-xsrf": "true"}, data={
                    "username": os.environ["WAZUH_INDEXER_ADMIN_USER"],
                    "password": os.environ["WAZUH_INDEXER_ADMIN_PASSWORD"],
                })
                if not login.ok:
                    raise RuntimeError(f"dashboard login returned HTTP {login.status}")
                page.goto(base + "/app/wz-home", wait_until="domcontentloaded", timeout=90000)
                for _ in range(180):
                    if done:
                        return
                    page.wait_for_timeout(1000)
                raise RuntimeError("the Wazuh app's health check did not write the alerts index pattern within 3 minutes")
            except (Error, RuntimeError):
                # A dashboard that has just started can be slow to serve its
                # first pages; a second sign-in starts from a new browser.
                if attempt == 2:
                    raise
            finally:
                context.close()


def open_dashboard(page, base, title, time_range):
    # The dashboard app can show its index before it handles a view URL on
    # the first visit. Wait for the list and follow the saved dashboard link.
    page.goto(f"{base}/app/dashboards#/list", wait_until="domcontentloaded", timeout=60000)
    link = page.get_by_role("link", name=title, exact=True)
    href = link.get_attribute("href", timeout=60000)
    from_time, to_time = time_range
    state = f"(filters:!(),refreshInterval:(pause:!t,value:0),time:(from:'{from_time}',to:'{to_time}'))"
    page.goto(f"{base}/app/dashboards{href[href.index('#'):].split('?')[0]}?_g={quote(state)}",
              wait_until="domcontentloaded", timeout=60000)


def panel_specs(objects, board):
    specs = []
    for ref in board["references"]:
        obj = objects[f"{ref['type']}/{ref['id']}"]
        attrs = obj["attributes"]
        kind = ref["type"]
        legend = False
        checked_columns = []
        columns = []
        if kind == "visualization":
            vis = json.loads(attrs["visState"])
            kind = vis["type"]
            legend = kind == "histogram" and len(vis["aggs"]) > 2
            if kind == "table":
                fields = {"rule.description", "data.neodesk.server.instance", "data.neodesk.server.url"}
                checked_columns = [agg["params"]["customLabel"] for agg in vis["aggs"]
                                   if agg["params"].get("field") in fields]
                columns = [agg["params"]["customLabel"] for schema in ("bucket", "metric")
                           for agg in vis["aggs"] if agg["schema"] == schema]
            elif kind == "vega":
                spec = json.loads(vis["params"]["spec"])
                headers = [mark for mark in spec.get("marks", []) if mark.get("name", "").startswith("header-")]
                if headers:
                    kind = "vegatable"
                    columns = [mark["encode"]["update"]["text"]["value"] for mark in headers]
                    # Times, rules, devices and event types must show in full.
                    checked_columns = [label for label in columns
                                       if label in {"Alert time", "Rule", "Device", "Event"}]
        specs.append({"kind": kind, "title": attrs["title"], "legend": legend, "columns": columns,
                      "checkedColumns": checked_columns, "hasHeartbeat": obj["id"] in {
                          "neodesk-events-over-time", "neodesk-alert-levels", "neodesk-alerts-by-installation",
                          "neodesk-top-rules", "neodesk-latest-events",
                      }})
    return specs


def sample_window(start, end):
    start = datetime.fromisoformat(start).astimezone(timezone.utc)
    end = datetime.fromisoformat(end).astimezone(timezone.utc)
    start -= timedelta(seconds=8)
    end += timedelta(seconds=8)
    return [value.isoformat(timespec="seconds").replace("+00:00", "Z") for value in (start, end)]


def capture_grid(page, filename):
    grid = page.locator(".react-grid-layout")
    height = grid.evaluate("el => Math.ceil(el.getBoundingClientRect().height)")
    page.set_viewport_size({"width": VIEWPORT_WIDTH, "height": height + 240})
    grid.screenshot(path=filename, scale="css", animations="disabled")


def tile(page, title):
    return page.locator('[data-test-subj="embeddablePanel"]').filter(
        has=page.locator(".embPanel__titleText", has_text=re.compile(f"^{re.escape(title)}$")))


def capture_section(page, path, first, last):
    grid = page.locator(".react-grid-layout").bounding_box()
    top = tile(page, first).bounding_box()["y"] - 8
    bottom = tile(page, last).bounding_box()
    page.screenshot(path=path, scale="css", animations="disabled",
                    clip={"x": grid["x"], "y": top, "width": grid["width"],
                          "height": bottom["y"] + bottom["height"] - top + 8})


def verify_installation_filter(page):
    table = tile(page, "Alerts by installation")
    first = table.get_by_text(INSTALLATIONS[0], exact=True)
    other = table.get_by_text(INSTALLATIONS[1], exact=True)
    expect(first).to_be_visible(timeout=5000)
    expect(other).to_be_visible(timeout=5000)
    first.locator('xpath=ancestor::div[@role="gridcell"]').focus()
    page.keyboard.press("Enter")
    page.get_by_role("button", name=f"Filter for value: {INSTALLATIONS[0]}", exact=True).click(timeout=5000)
    expect(other).to_have_count(0, timeout=10000)


def alert_link(base, alert_id, manager, start, end):
    """The console's link to one alert (web-ui, integrations/wazuh/agents.ts):
    alert-link.txt holds its form, and the console's own test compares the two."""
    link = Path(__file__).with_name("alert-link.txt").read_text().strip()
    for name, value in {"dashboard": base, "alert_id": alert_id, "manager": manager, "from": start, "to": end}.items():
        link = link.replace("{" + name + "}", value)
    page, query = link.split("?", 1)
    parts = [part.split("=", 1) for part in query.split("&")]
    return page + "?" + "&".join(f"{name}={quote(value, safe='')}" for name, value in parts)


def verify_alert_link(context, base, alert):
    """Open the console's link to an alert: Discover shows that one alert, and
    none for an id Wazuh doesn't have."""
    at = datetime.fromisoformat(alert["timestamp"]).astimezone(timezone.utc)
    around = [(at + timedelta(minutes=m)).isoformat(timespec="milliseconds").replace("+00:00", "Z") for m in (-1, 1)]
    for alert_id, hits in ((alert["id"], "1"), ("1.1", None)):
        page = context.new_page()
        try:
            page.goto(alert_link(base, alert_id, alert["manager"]["name"], *around),
                      wait_until="domcontentloaded", timeout=60000)
            if hits:
                expect(page.locator('[data-test-subj="discoverQueryHits"]')).to_have_text(hits, timeout=60000)
                expect(page.locator("body")).to_contain_text(alert_id, timeout=10000)
            else:
                expect(page.locator('[data-test-subj="discoverNoResults"]')).to_be_visible(timeout=60000)
        finally:
            page.close()
    print("  Chromium opened an alert through the console's link", flush=True)


def verify_browser(objects, dashboard, start, end, *, heartbeat_instance=None, alert=None):
    base = os.environ["WAZUH_DASHBOARD_URL"]
    time_range = sample_window(start, end)
    output = os.environ.get("WZ_DASH_SCREENSHOTS")
    if output:
        output = Path(output)
        if heartbeat_instance:
            output /= "heartbeat"
        output.mkdir(parents=True, exist_ok=True)
    failures = []
    with sync_playwright() as playwright, playwright.chromium.launch() as browser:
        # The heartbeat pass asserts only empty panels without errors, which
        # don't depend on the theme.
        for theme in ("light",) if heartbeat_instance else ("light", "dark"):
            dashboard.request("/api/opensearch-dashboards/settings", method="POST",
                              body={"changes": {"theme:darkMode": theme == "dark", "dateFormat:tz": "UTC"}})
            # up.sh creates a short-lived CA for this test instance.
            context = browser.new_context(ignore_https_errors=True, viewport={"width": VIEWPORT_WIDTH, "height": 1200})
            login = context.request.post(base + "/auth/login", headers={"osd-xsrf": "true"}, data={
                "username": os.environ["WAZUH_INDEXER_ADMIN_USER"],
                "password": os.environ["WAZUH_INDEXER_ADMIN_PASSWORD"],
            })
            if not login.ok:
                raise RuntimeError(f"browser dashboard login returned HTTP {login.status}")
            if alert and theme == "light":
                verify_alert_link(context, base, alert)
            for obj in objects.values():
                if obj["type"] != "dashboard":
                    continue
                panels = panel_specs(objects, obj)
                page = context.new_page()
                errors = []
                page.on("pageerror", lambda error: errors.append(error.message))
                try:
                    open_dashboard(page, base, obj["attributes"]["title"], time_range)
                    args = {"panels": panels, "errorSelector": PANEL_ERROR, "heartbeatOnly": heartbeat_instance is not None}
                    page.wait_for_function(PANELS_READY, arg=args, timeout=60000)
                    problems = page.evaluate(CHECK_PANELS, args)
                    if not heartbeat_instance and theme == "light":
                        # The time column must fit on narrower and wider screens too.
                        for width in OTHER_WIDTHS:
                            page.set_viewport_size({"width": width, "height": 1200})
                            page.wait_for_timeout(1500)
                            page.wait_for_function(PANELS_READY, arg=args, timeout=60000)
                            problems += [f"{problem} at {width} px" for problem in page.evaluate(CHECK_PANELS, args)]
                        page.set_viewport_size({"width": VIEWPORT_WIDTH, "height": 1200})
                        page.wait_for_timeout(1500)
                    if problems or errors:
                        failures.extend(f"{obj['id']} ({theme}): {problem}" for problem in problems + errors)
                    else:
                        scenario = "heartbeat only" if heartbeat_instance else "full data"
                        print(f"  Chromium checked {len(panels)} panels on {obj['id']} in {theme} ({scenario})", flush=True)
                    if output and not problems and not errors:
                        name = obj["id"].removeprefix("neodesk-")
                        capture_grid(page, output / f"wazuh-dashboard-{name}-{theme}.png")
                        if name == "overview" and not heartbeat_instance:
                            capture_section(page, output / f"wazuh-dashboard-overview-summary-{theme}.png",
                                            "Events over time", "Alerts by level")
                        if name == "sign-ins-and-accounts" and not heartbeat_instance:
                            capture_section(page, output / f"wazuh-dashboard-sign-ins-and-accounts-summary-{theme}.png",
                                            "Successful and failed sign-ins", "Latest brute-force alerts")
                        if name == "security-events" and not heartbeat_instance:
                            capture_section(page, output / f"wazuh-dashboard-security-events-summary-{theme}.png",
                                            "Security reports over time by type", "Security reports by reason")
                    if obj["id"] == "neodesk-overview" and not problems:
                        if heartbeat_instance:
                            expect(tile(page, "Alerts by installation").get_by_text(heartbeat_instance, exact=True)).to_be_visible()
                        else:
                            verify_installation_filter(page)
                except (AssertionError, Error) as error:
                    alerts = page.locator('[role="alert"]').all_text_contents()
                    failures.append(f"{obj['id']} ({theme}) browser render failed: {error}. Page alerts: {alerts}. "
                                    f"Browser errors: {errors}")
                finally:
                    page.close()
            context.close()
    if failures:
        raise RuntimeError("\n  ".join(failures))

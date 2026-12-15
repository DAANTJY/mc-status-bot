// MC Status Bot dashboard. Read-only: it only GETs /api/v1/status and /api/v1/series,
// shows UTC timestamps in the browser's time zone and draws the charts and uptime strips as plain SVG.
// No external assets, no inline script or style attributes (CSP).
(function () {
  "use strict";
  var REFRESH_MS = 15000, SERIES_MS = 60000;
  var NL = document.documentElement.lang === "nl", LOCALE = NL ? "nl-NL" : "en-GB";
  // Dutch translations of the strings this script writes; English is the source language.
  var DICT = {
    "Stale": "Verouderd", "Unknown": "Onbekend", "last hour": "laatste uur", "last 24h": "laatste 24u",
    "last 7 days": "laatste 7 dagen", "No samples in this period yet.": "Nog geen metingen in deze periode.",
    "no data": "geen data", "Total": "Totaal", "players": "spelers", "no samples": "geen metingen",
    "partly online": "deels online", "Samples": "Metingen", "Insufficient data": "Onvoldoende gegevens",
    "change since the start of the period": "verschil sinds begin van de gekozen periode",
    "Chart data temporarily unavailable.": "Grafiekgegevens tijdelijk niet beschikbaar.",
    "connected": "verbonden", "not connected": "niet verbonden", "Copied": "Gekopieerd", "Copy address": "Kopieer adres",
    "of": "van", "slots": "plekken"
  };
  var ERRORS_NL = { timeout: "time-out (geen antwoord)", connection_refused: "verbinding geweigerd", dns: "DNS-fout (hostnaam niet gevonden)",
    network: "netwerkfout", protocol: "onverwacht antwoord van server", internal: "interne fout" };
  function tr(s) { return (NL && DICT[s]) || s; }
  function errText(e) { return (NL && ERRORS_NL[e.category]) || e.message; }
  var LABELS = { online: "Online", offline: "Offline", stale: tr("Stale"), unknown: tr("Unknown") };
  var RANGE_SHORT = { "1h": tr("last hour"), "24h": tr("last 24h"), "7d": tr("last 7 days") };
  var SVGNS = "http://www.w3.org/2000/svg";
  var range = "24h", series = null, userPicked = false;

  // ---------- helpers
  function $(sel, root) { return (root || document).querySelector(sel); }
  function all(sel) { return document.querySelectorAll(sel); }
  function setText(e, text) { if (e) { e.textContent = text; } }
  function setField(edition, name, text) { all('[data-ed="' + edition + '"][data-field="' + name + '"]').forEach(function (e) { e.textContent = text; }); }
  function cls(edition) { return edition === "bedrock" ? "bedrock" : "java"; }
  function el(tag, className, text) {
    var e = document.createElement(tag);
    if (className) { e.className = className; }
    if (text !== undefined) { e.textContent = text; }
    return e;
  }
  function svg(tag, attrs) {
    var e = document.createElementNS(SVGNS, tag);
    Object.keys(attrs || {}).forEach(function (k) { e.setAttribute(k, attrs[k]); });
    return e;
  }
  function fmtDuration(sec) {
    sec = Math.max(0, Math.floor(sec));
    if (sec < 60) { return sec + "s"; }
    var d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600), m = Math.floor(sec % 3600 / 60), hu = NL ? "u " : "h ";
    return d > 0 ? d + "d " + h + hu + m + "m" : (h > 0 ? h + hu + m + "m" : m + "m");
  }
  function fmtTime(d, withDay) {
    var o = { hour: "2-digit", minute: "2-digit" };
    if (withDay) { o.weekday = "short"; o.day = "numeric"; }
    return d.toLocaleString(LOCALE, o);
  }
  function fmtPct(p) { return (Math.floor(p * 100) / 100).toFixed(2) + "%"; }
  function shortTime(e, iso) {
    if (!e) { return; }
    e.setAttribute("datetime", iso || "");
    var d = iso ? new Date(iso) : null;
    if (!d || isNaN(d.getTime())) { e.textContent = "—"; return; }
    e.title = d.toLocaleString(LOCALE);
    e.textContent = e.hasAttribute("data-short") ? fmtTime(d, d.toDateString() !== new Date().toDateString()) : d.toLocaleString(LOCALE);
  }
  function localize() { all("time[datetime]").forEach(function (e) { shortTime(e, e.getAttribute("datetime")); }); }
  function niceMax(v) {
    if (!(v > 0)) { return 1; }
    var p = Math.pow(10, Math.floor(Math.log10(v))), n = v / p;
    return (n <= 1 ? 1 : n <= 2 ? 2 : n <= 5 ? 5 : 10) * p;
  }
  // smooth path through points without overshoot (horizontal tangents at every point)
  function smooth(pts) {
    return pts.map(function (p, i) {
      if (!i) { return "M" + p[0].toFixed(1) + " " + p[1].toFixed(1); }
      var q = pts[i - 1], mx = ((q[0] + p[0]) / 2).toFixed(1);
      return "C" + mx + " " + q[1].toFixed(1) + " " + mx + " " + p[1].toFixed(1) + " " + p[0].toFixed(1) + " " + p[1].toFixed(1);
    }).join("");
  }
  function segments(vals) {
    var out = [], cur = [];
    vals.forEach(function (v, i) { if (v === null) { if (cur.length) { out.push(cur); } cur = []; } else { cur.push([i, v]); } });
    if (cur.length) { out.push(cur); }
    return out;
  }

  // ---------- derived series
  function length() { return series.editions.length ? series.editions[0].points.length : 0; }
  function values(fn) { var out = []; for (var i = 0; i < length(); i++) { out.push(fn(i)); } return out; }
  function total(i) {
    var sum = null;
    series.editions.forEach(function (e) { var v = e.points[i].players_max; if (v !== null) { sum = (sum || 0) + v; } });
    return sum;
  }
  function avgLatency(i) {
    var s = 0, n = 0;
    series.editions.forEach(function (e) { var v = e.points[i].latency_ms; if (v !== null) { s += v; n++; } });
    return n ? s / n : null;
  }

  // ---------- tooltip
  var tip;
  function showTip(x, y, title, rows) {
    tip.replaceChildren(el("div", "tt-time", title));
    rows.forEach(function (r) {
      var row = el("div", "tt-row" + (r.total ? " tt-total" : "")), label = el("span");
      if (r.cls) { label.appendChild(el("i", "sw " + r.cls)); }
      label.appendChild(document.createTextNode(r.label));
      row.appendChild(label);
      row.appendChild(el("strong", "", r.value));
      tip.appendChild(row);
    });
    tip.hidden = false;
    var w = tip.offsetWidth, h = tip.offsetHeight;
    tip.style.left = Math.min(x + 14, window.innerWidth - w - 8) + "px";
    tip.style.top = Math.max(8, y - h - 12) + "px";
  }
  function hideTip() { tip.hidden = true; }

  // ---------- area/line chart: one series on one y-axis; the tooltip breaks it down per edition
  // opts: { vals, key (per-edition field), color, area, minMax, axis(v), value(v), totalLabel }
  function drawChart(box, opts) {
    if (!box || !series) { return; }
    var vals = opts.vals, n = vals.length, w = box.clientWidth, h = box.clientHeight;
    if (!w || !h || !n) { return; }
    var max = Math.max.apply(null, vals.map(function (v) { return v === null ? -1 : v; }));
    if (max < 0) { box.replaceChildren(el("p", "chart-empty", tr("No samples in this period yet."))); return; }

    var pad = { l: 30, r: 6, t: 6, b: 20 }, ymax = niceMax(Math.max(max * 1.2, opts.minMax));
    var pw = w - pad.l - pad.r, ph = h - pad.t - pad.b;
    var x = function (i) { return pad.l + (n > 1 ? i * pw / (n - 1) : pw / 2); };
    var y = function (v) { return pad.t + ph * (1 - v / ymax); };
    var root = svg("svg", { viewBox: "0 0 " + w + " " + h, width: w, height: h, "aria-hidden": "true" });

    var lead = ymax / Math.pow(10, Math.floor(Math.log10(ymax))), steps = lead === 2 ? 4 : 5;
    for (var k = 0; k <= steps; k++) {
      var gv = ymax * k / steps;
      root.appendChild(svg("line", { "class": "grid-line", x1: pad.l, x2: w - pad.r, y1: y(gv), y2: y(gv) }));
      var lt = svg("text", { "class": "axis-label", x: pad.l - 6, y: y(gv) + 3, "text-anchor": "end" });
      lt.textContent = opts.axis(gv);
      root.appendChild(lt);
    }
    var withDay = series.range === "7d", first = series.editions[0].points, ticks = Math.max(2, Math.min(8, Math.floor(pw / 70)));
    for (var t = 0; t <= ticks; t++) {
      var i = Math.round(t * (n - 1) / ticks);
      var xt = svg("text", { "class": "axis-label", x: x(i), y: h - 4, "text-anchor": t === 0 ? "start" : t === ticks ? "end" : "middle" });
      xt.textContent = fmtTime(new Date(first[i].t), withDay);
      root.appendChild(xt);
    }
    segments(vals).forEach(function (seg) {
      var pts = seg.map(function (s) { return [x(s[0]), y(s[1])]; });
      if (pts.length === 1) { root.appendChild(svg("circle", { "class": "hover-dot", cx: pts[0][0], cy: pts[0][1], r: 3 })); return; }
      var d = smooth(pts);
      if (opts.area) {
        root.appendChild(svg("path", { "class": "area",
          d: d + "L" + pts[pts.length - 1][0].toFixed(1) + " " + y(0) + "L" + pts[0][0].toFixed(1) + " " + y(0) + "Z" }));
      }
      root.appendChild(svg("path", { "class": "line", d: d }));
    });

    var cross = svg("line", { "class": "crosshair", y1: pad.t, y2: pad.t + ph, visibility: "hidden" });
    var dot = svg("circle", { "class": "hover-dot", r: 4.5, visibility: "hidden" });
    var hit = svg("rect", { "class": "hit", x: pad.l, y: pad.t, width: pw, height: ph });
    root.appendChild(cross); root.appendChild(dot); root.appendChild(hit);
    hit.addEventListener("mousemove", function (ev) {
      var r = root.getBoundingClientRect();
      var i = Math.max(0, Math.min(n - 1, Math.round((ev.clientX - r.left - pad.l) / pw * (n - 1))));
      cross.setAttribute("x1", x(i)); cross.setAttribute("x2", x(i)); cross.setAttribute("visibility", "visible");
      if (vals[i] === null) { dot.setAttribute("visibility", "hidden"); }
      else { dot.setAttribute("cx", x(i)); dot.setAttribute("cy", y(vals[i])); dot.setAttribute("visibility", "visible"); }
      var rows = series.editions.map(function (e) {
        var v = e.points[i][opts.key];
        return { cls: cls(e.edition), label: e.name, value: v === null ? tr("no data") : opts.value(v) };
      });
      if (series.editions.length > 1) { rows.push({ total: true, label: opts.totalLabel, value: vals[i] === null ? "—" : opts.value(vals[i]) }); }
      showTip(ev.clientX, ev.clientY, fmtTime(new Date(first[i].t), true), rows);
    });
    hit.addEventListener("mouseleave", function () {
      cross.setAttribute("visibility", "hidden"); dot.setAttribute("visibility", "hidden"); hideTip();
    });
    box.replaceChildren(root);
  }

  // ---------- uptime strips
  function drawStrips() {
    if (!series) { return; }
    var withDay = series.range === "7d";
    series.editions.forEach(function (e) {
      var strip = $('[data-ed="' + e.edition + '"][data-field="strip"]');
      if (!strip) { return; }
      strip.replaceChildren();
      e.points.forEach(function (p) {
        var state = p.online_pct === null ? "none" : p.online_pct >= 100 ? "up" : p.online_pct <= 0 ? "down" : "partial";
        var b = el("span", state);
        b.addEventListener("mouseenter", function (ev) {
          showTip(ev.clientX, ev.clientY, fmtTime(new Date(p.t), withDay), [
            { label: "Status", value: tr(state === "none" ? "no samples" : state === "up" ? "online" : state === "down" ? "offline" : "partly online") },
            { label: "Online", value: p.online_pct === null ? "—" : p.online_pct.toFixed(1) + "%" },
            { label: "Ping", value: p.latency_ms === null ? "—" : Math.round(p.latency_ms) + " ms" },
            { label: tr("Samples"), value: String(p.samples) }
          ]);
        });
        b.addEventListener("mouseleave", hideTip);
        strip.appendChild(b);
      });
    });
  }

  function drawAvailability() {
    var samples = 0, online = 0;
    series.editions.forEach(function (e) {
      e.points.forEach(function (p) { if (p.samples) { samples += p.samples; online += p.samples * p.online_pct / 100; } });
    });
    var pct = samples ? online / samples * 100 : null;
    setText($('[data-bind="kpi.avail"]'), pct === null ? tr("Insufficient data") : fmtPct(pct));
    setText($('[data-bind="kpi.avail-range"]'), RANGE_SHORT[series.range] || "");
    var m = $('[data-bind="kpi.avail-meter"]');
    if (m) { m.value = pct === null ? 0 : pct; }
  }

  function drawDelta() {
    var vals = values(total).filter(function (v) { return v !== null; });
    var d = $('[data-bind="kpi.delta"]');
    if (!d) { return; }
    if (vals.length < 2) { d.textContent = ""; d.className = "delta"; return; }
    var diff = vals[vals.length - 1] - vals[0];
    d.className = "delta" + (diff > 0 ? " up" : diff < 0 ? " down" : "");
    d.textContent = diff > 0 ? "↑ +" + diff : diff < 0 ? "↓ " + diff : "";
    d.title = tr("change since the start of the period");
  }

  // sparkline: one line plus a flat fill, no axes; gaps (null) break the line
  function drawSpark(box, vals) {
    if (!box) { return; }
    var w = box.clientWidth, h = box.clientHeight, n = vals.length;
    var nums = vals.filter(function (v) { return v !== null; });
    if (!w || !h || nums.length < 2) { box.replaceChildren(); return; }
    // baseline at zero so tiny wobbles (1 ms) stay flat; headroom keeps the line off the top edge
    var lo = 0, hi = Math.max(1, Math.max.apply(null, nums) * 1.3);
    var x = function (i) { return i * w / (n - 1); };
    var y = function (v) { return 2 + (h - 4) * (1 - (v - lo) / (hi - lo)); };
    var root = svg("svg", { viewBox: "0 0 " + w + " " + h, width: w, height: h });
    segments(vals).forEach(function (seg) {
      if (seg.length < 2) { return; }
      var pts = seg.map(function (s) { return [x(s[0]), y(s[1])]; }), d = smooth(pts);
      root.appendChild(svg("path", { "class": "line", d: d }));
    });
    box.replaceChildren(root);
  }
  function availPct(i) {
    var s = 0, n = 0;
    series.editions.forEach(function (e) { var p = e.points[i]; if (p.online_pct !== null) { s += p.online_pct * p.samples; n += p.samples; } });
    return n ? s / n : null;
  }

  function drawAll() {
    if (!series) { return; }
    drawChart($("#chart-players"), { vals: values(total), key: "players_max", area: true, minMax: 4,
      axis: function (v) { return String(Math.round(v)); }, value: function (v) { return v + " " + tr("players"); }, totalLabel: tr("Total") });
    drawSpark($("#spark-players"), values(total));
    drawSpark($("#spark-latency"), values(avgLatency));
    drawSpark($("#spark-avail"), values(availPct));
    drawStrips();
    drawAvailability();
    drawDelta();
  }

  function filled(data) {
    var n = 0;
    (data.editions[0] ? data.editions[0].points : []).forEach(function (p) { if (p.samples) { n++; } });
    return n;
  }
  function setRange(r) {
    range = r;
    all("button[data-range]").forEach(function (b) { var on = b.getAttribute("data-range") === r; b.classList.toggle("on", on); b.setAttribute("aria-pressed", on ? "true" : "false"); });
    loadSeries();
  }
  function loadSeries() {
    fetch("api/v1/series?range=" + encodeURIComponent(range), { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { if (!r.ok) { throw new Error(String(r.status)); } return r.json(); })
      .then(function (data) {
        // a freshly started bot has too little history for 24h: show the last hour until the user picks
        if (!userPicked && data.range === "24h" && filled(data) < 6) { setRange("1h"); return; }
        series = data; drawAll();
      })
      .catch(function () {
        ["#chart-players"].forEach(function (s) {
          var b = $(s);
          if (b && !series) { b.replaceChildren(el("p", "chart-empty", tr("Chart data temporarily unavailable."))); }
        });
      });
  }

  // ---------- live status
  function renderServer(s) {
    var card = $('.server[data-edition="' + s.edition + '"]');
    if (card) {
      card.className = "edition server avail-" + s.availability;
      setText($('[data-field="availability"]', card), LABELS[s.availability] || LABELS.unknown);
    }
    setField(s.edition, "version", s.version || "—");
    setField(s.edition, "protocol", s.protocol ? String(s.protocol) : "—");
    setField(s.edition, "error", s.error ? errText(s.error) : "—");
    all('[data-ed="' + s.edition + '"][data-field="error"]').forEach(function (e) { e.classList.toggle("bad-text", !!s.error); });
    shortTime($('[data-ed="' + s.edition + '"][data-field="checked_at"]'), s.checked_at);
    setField(s.edition, "players", s.players_online === null ? "—" : s.players_online + " / " + (s.players_max === null ? "?" : s.players_max));
    var up = $('[data-ed="' + s.edition + '"][data-field="online_for"]');
    if (up) {
      up.setAttribute("data-since", s.status_since || "");
      up.setAttribute("data-avail", s.availability);
    }
    var names = $('[data-ed="' + s.edition + '"][data-field="names"]');
    if (names) {
      names.replaceChildren();
      if (s.player_names && s.player_names.length) {
        var ul = el("ul");
        s.player_names.forEach(function (n) { ul.appendChild(el("li", "", n)); });
        names.appendChild(ul);
      }
    }
  }

  // "online for" counters tick every second from the last status change
  function tickUptimes() {
    all('[data-field="online_for"]').forEach(function (e) {
      var since = e.getAttribute("data-since"), online = e.getAttribute("data-avail") === "online";
      var t = since ? new Date(since).getTime() : NaN;
      e.className = online ? "up-text" : "muted";
      e.textContent = online && !isNaN(t) ? fmtDuration((Date.now() - t) / 1000) : "—";
    });
  }

  function renderKPIs(servers) {
    var players = null, cap = null, lat = 0, latN = 0, onlineN = 0;
    servers.forEach(function (s) {
      if (s.availability !== "online") { return; }
      onlineN++;
      if (s.players_online !== null) { players = (players || 0) + s.players_online; }
      if (s.players_max !== null) { cap = (cap || 0) + s.players_max; }
      if (s.latency_ms !== null) { lat += s.latency_ms; latN++; }
    });
    setText($('[data-bind="kpi.players"]'), players === null ? "—" : String(players));
    setText($('[data-bind="kpi.capacity"]'), cap === null ? "" : "/ " + cap);
    setText($('[data-bind="kpi.online"]'), String(onlineN));
    var om = $('[data-bind="kpi.online-meter"]');
    if (om) { om.value = onlineN; }
    var occ = players !== null && cap ? Math.min(100, players * 100 / cap) : null;
    var g = $('[data-bind="gauge.occupancy"]');
    if (g) { g.setAttribute("stroke-dasharray", (occ === null ? 0 : occ).toFixed(1) + " 100"); }
    setText($('[data-bind="gauge.occupancy-text"]'), occ === null ? "—" : fmtPct(occ));
    setText($('[data-bind="gauge.occupancy-sub"]'), (players || 0) + " " + tr("of") + " " + (cap === null ? "—" : cap) + " " + tr("slots"));
    setText($('[data-bind="kpi.latency"]'), latN ? Math.round(lat / latN) + " ms" : "—");
  }

  function refresh() {
    fetch("api/v1/status", { credentials: "same-origin", cache: "no-store" })
      .then(function (r) { if (!r.ok) { throw new Error(String(r.status)); } return r.json(); })
      .then(function (data) {
        data.servers.forEach(renderServer);
        renderKPIs(data.servers);
        tickUptimes();
        var pill = $('[data-bind="bot.pill"]');
        if (pill) { pill.className = "side-bot " + (data.bot.healthy ? "ok" : "bad"); }
        setText($('[data-bind="bot.healthy"]'), tr(data.bot.healthy ? "Bot online" : "Bot offline"));
        setText($('[data-bind="bot.uptime"]'), fmtDuration(data.bot.uptime_seconds));
        if (data.bot.discord) { setText($('[data-bind="bot.discord"]'), tr(data.bot.discord.connected ? "connected" : "not connected")); }
        setText($('[data-bind="sys.goroutines"]'), String(data.system.goroutines));
      })
      .catch(function () { /* keep last rendered values; next tick retries */ });
  }

  document.addEventListener("DOMContentLoaded", function () {
    tip = $("#tooltip");
    localize();
    all("button[data-range]").forEach(function (b) {
      b.addEventListener("click", function () { userPicked = true; setRange(b.getAttribute("data-range")); });
    });
    all(".side-nav a").forEach(function (a) {
      a.addEventListener("click", function () { all(".side-nav a").forEach(function (o) { o.classList.toggle("on", o === a); }); });
    });
    // copy server address to the clipboard (local only, nothing is sent)
    all("button[data-copy]").forEach(function (b) {
      b.addEventListener("click", function () {
        if (!navigator.clipboard) { return; }
        navigator.clipboard.writeText(b.getAttribute("data-copy")).then(function () {
          b.classList.add("done"); b.title = tr("Copied");
          setTimeout(function () { b.classList.remove("done"); b.title = tr("Copy address"); }, 1500);
        });
      });
    });
    var resizeTimer;
    window.addEventListener("resize", function () { clearTimeout(resizeTimer); resizeTimer = setTimeout(drawAll, 150); });
    refresh();
    loadSeries();
    tickUptimes();
    setInterval(tickUptimes, 1000);
    setInterval(function () { if (!document.hidden) { refresh(); } }, REFRESH_MS);
    setInterval(function () { if (!document.hidden) { loadSeries(); } }, SERIES_MS);
  });
})();

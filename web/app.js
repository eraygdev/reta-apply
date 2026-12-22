var ANALYZE_DEBOUNCE_MS = 200;
var COLLAPSE_THRESHOLD_LINES = 10;
var COLLAPSED_HEAD_LINES = 8;
var SELECTION_SCROLL_EDGE_PX = 28;
var SELECTION_SCROLL_MIN_STEP_PX = 2;
var SELECTION_SCROLL_MAX_STEP_PX = 24;
var SELECTION_SCROLL_DIVISOR = 4;
var WHEEL_LINE_HEIGHT_PX = 20;
var DRAG_THRESHOLD_PX = 4;

var MAX_INPUT_HISTORY = 50;

var token = window.RetaApplyCommon.getSessionToken();
var clientId =
  Math.random().toString(36).slice(2) + Date.now().toString(36);
var eventSource = null;
var analysisData = null;
var selectedCand = {};
var checkedMap = {};
var expandedMap = {};
var appliedMap = {};
var rawViewMap = {};
var applyTiers = { green: true, yellow: false, red: false };
var inputHistory = [];
var inputHistoryIndex = -1;
var activeFilter = null;
var debounceTimer = null;
var isBusy = false;
var pendingReanalyze = false;
var pendingReanalyzeReset = false;
var isInputCollapsed = false;
var isExplicitClose = false;
var forceModal = window.RetaApplyCommon.createForceModalController({
  modalId: "forceModal",
  bodyId: "forceModalBody",
  confirmBtnId: "confirmForceBtn",
});
var suppressExpandClick = false;
var dragScrollState = {
  container: null,
  startX: 0,
  hasDragged: false,
  speedX: 0,
  rafId: 0,
};

function showToast(msg, variant) {
  var cls = variant || "ok";
  window.RetaApplyCommon.showToastElement("toast", msg, "toast " + cls);
}

var escapeHtml = window.RetaApplyCommon.escapeHtml;

function fetchJSON(url, opts) {
  return window.RetaApplyCommon.fetchJSON(token, url, opts);
}

function setButtonLabel(btn, text) {
  if (!btn) return;
  var span = btn.querySelector("span");
  if (span) {
    span.textContent = text;
    return;
  }
  btn.textContent = text;
}

function getButtonLabel(btn) {
  if (!btn) return "";
  var span = btn.querySelector("span");
  return span ? span.textContent : btn.textContent;
}

function setBusy(busy, targetBtn, busyLabel) {
  isBusy = busy;
  var lockIDs = [
    "inputUndoBtn",
    "inputRedoBtn",
    "clipboardBtn",
    "reanalyzeBtn",
    "undoBtn",
    "redoBtn",
    "clearInputBtn",
    "applyTierBtn",
    "applySelectedBtn",
  ];
  lockIDs.forEach(function (id) {
    var btn = document.getElementById(id);
    if (!btn) return;
    if (busy) {
      if (!btn.classList.contains("btn-icon-only") && !btn.dataset.origLabel) {
        btn.dataset.origLabel = getButtonLabel(btn);
      }
      btn.disabled = true;
    } else {
      if (btn.dataset.origLabel) {
        setButtonLabel(btn, btn.dataset.origLabel);
        delete btn.dataset.origLabel;
      }
      btn.disabled = false;
    }
  });

  document.querySelectorAll(".btn-apply-one").forEach(function (btn) {
    if (busy) {
      btn.disabled = true;
    }
  });

  if (busy && targetBtn && busyLabel) {
    if (!targetBtn.dataset.origLabel) {
      targetBtn.dataset.origLabel = getButtonLabel(targetBtn);
    }
    setButtonLabel(targetBtn, busyLabel);
  }

  if (!busy) {
    render();
    updateInputHistoryButtons();
    if (pendingReanalyze) {
      var shouldReset = pendingReanalyzeReset;
      pendingReanalyze = false;
      pendingReanalyzeReset = false;
      reanalyze(shouldReset);
    }
  }
}

function updateInputHistoryButtons() {
  var undoBtn = document.getElementById("inputUndoBtn");
  var redoBtn = document.getElementById("inputRedoBtn");
  if (undoBtn) {
    undoBtn.disabled = isBusy || inputHistoryIndex <= 0;
  }
  if (redoBtn) {
    redoBtn.disabled =
      isBusy || inputHistoryIndex >= inputHistory.length - 1;
  }
}

function recordInputSnapshot(text) {
  var val = typeof text === "string" ? text : "";
  if (inputHistoryIndex >= 0 && inputHistory[inputHistoryIndex] === val) {
    updateInputHistoryButtons();
    return;
  }
  if (inputHistoryIndex < inputHistory.length - 1) {
    inputHistory = inputHistory.slice(0, inputHistoryIndex + 1);
  }
  inputHistory.push(val);
  if (inputHistory.length > MAX_INPUT_HISTORY) {
    inputHistory.shift();
  }
  inputHistoryIndex = inputHistory.length - 1;
  updateInputHistoryButtons();
}

function undoInputHistory() {
  if (isBusy || inputHistoryIndex <= 0) return;
  inputHistoryIndex--;
  var input = document.getElementById("markdownInput");
  if (input) {
    input.value = inputHistory[inputHistoryIndex];
  }
  updateInputMeta();
  updateInputHistoryButtons();
  reanalyze(true);
}

function redoInputHistory() {
  if (isBusy || inputHistoryIndex >= inputHistory.length - 1) return;
  inputHistoryIndex++;
  var input = document.getElementById("markdownInput");
  if (input) {
    input.value = inputHistory[inputHistoryIndex];
  }
  updateInputMeta();
  updateInputHistoryButtons();
  reanalyze(true);
}

function updateInputMeta() {
  var input = document.getElementById("markdownInput");
  var meta = document.getElementById("inputMeta");
  var clearBtn = document.getElementById("clearInputBtn");
  if (!input || !meta) return;
  var len = input.value.length;
  var opCount = analysisData ? analysisData.operations.length : 0;
  meta.textContent =
    len + " chars" + (opCount > 0 ? " · " + opCount + " block(s)" : "");
  if (clearBtn) {
    clearBtn.disabled = isBusy || len === 0;
  }
}

function onMarkdownInput() {
  updateInputMeta();
  scheduleReanalyze();
}

function clearInput() {
  if (isBusy) return;
  var input = document.getElementById("markdownInput");
  if (!input || input.value === "") return;
  recordInputSnapshot(input.value);
  input.value = "";
  recordInputSnapshot("");
  updateInputMeta();
  reanalyze(true);
}

function toggleInputCollapse() {
  isInputCollapsed = !isInputCollapsed;
  var panel = document.getElementById("inputPanel");
  var btn = document.getElementById("toggleInputBtn");
  if (panel) {
    panel.classList.toggle("is-collapsed", isInputCollapsed);
  }
  if (btn) {
    btn.textContent = isInputCollapsed ? "Expand" : "Collapse";
  }
}

function loadClipboard() {
  if (isBusy) return;
  var input = document.getElementById("markdownInput");
  if (input) {
    recordInputSnapshot(input.value);
  }
  var btn = document.getElementById("clipboardBtn");
  setBusy(true, btn, "Loading...");
  fetchJSON("/api/clipboard")
    .then(function (data) {
      if (!data.markdown) {
        setBusy(false);
        showToast("Clipboard is empty.", "warn");
        return;
      }
      if (input) {
        input.value = data.markdown;
      }
      recordInputSnapshot(data.markdown);
      setButtonLabel(btn, "Analyzing...");
      return fetchJSON("/api/analyze", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({ markdown: data.markdown, scope: "web" }),
      }).then(function (analyzeRes) {
        appliedMap = {};
        selectedCand = {};
        checkedMap = {};
        expandedMap = {};
        rawViewMap = {};
        analysisData = analyzeRes.analysis;
        setBusy(false);
        showToast("Loaded clipboard and analyzed.", "ok");
      });
    })
    .catch(function (err) {
      setBusy(false);
      showToast("Clipboard error: " + err.message, "err");
    });
}

function scheduleReanalyze() {
  clearTimeout(debounceTimer);
  debounceTimer = setTimeout(function () {
    reanalyze(true);
  }, ANALYZE_DEBOUNCE_MS);
}

function loadInitialAnalysis() {
  if (isBusy) return;
  var btn = document.getElementById("reanalyzeBtn");
  setBusy(true, btn, "Analyzing...");
  fetchJSON("/api/analyze?scope=web")
    .then(function (data) {
      var input = document.getElementById("markdownInput");
      if (input && data.markdown) {
        input.value = data.markdown;
      }
      recordInputSnapshot(input ? input.value : "");
      analysisData = data.analysis;
      setBusy(false);
    })
    .catch(function (err) {
      setBusy(false);
      showToast("Analyze failed: " + err.message, "err");
    });
}

function reanalyze(resetState) {
  if (isBusy) {
    pendingReanalyze = true;
    pendingReanalyzeReset = pendingReanalyzeReset || !!resetState;
    return;
  }
  var btn = document.getElementById("reanalyzeBtn");
  var input = document.getElementById("markdownInput");
  var md = input ? input.value : "";
  setBusy(true, btn, "Analyzing...");
  fetchJSON("/api/analyze", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ markdown: md, scope: "web" }),
  })
    .then(function (data) {
      if (resetState) {
        appliedMap = {};
        selectedCand = {};
        checkedMap = {};
        expandedMap = {};
        rawViewMap = {};
      }
      if (input && data.markdown && !input.value) {
        input.value = data.markdown;
      }
      recordInputSnapshot(input ? input.value : md);
      analysisData = data.analysis;
      setBusy(false);
    })
    .catch(function (err) {
      setBusy(false);
      showToast("Analyze failed: " + err.message, "err");
    });
}

function toggleTierFilter(tier) {
  activeFilter = activeFilter === tier ? null : tier;
  render();
}

function clearTierFilter() {
  activeFilter = null;
  render();
}

function computeTierCounts() {
  var counts = {
    total: 0,
    applied: 0,
    green: 0,
    yellow: 0,
    blue: 0,
    red: 0,
  };
  if (!analysisData) return counts;
  analysisData.operations.forEach(function (op) {
    counts.total++;
    if (appliedMap[op.id]) {
      counts.applied++;
      return;
    }
    if (Object.prototype.hasOwnProperty.call(counts, op.tier)) {
      counts[op.tier]++;
    }
  });
  return counts;
}

function getVisibleOps() {
  if (!analysisData) return [];
  return analysisData.operations.filter(function (op) {
    return !activeFilter || (!appliedMap[op.id] && op.tier === activeFilter);
  });
}

function getTierBadge(op, isApplied) {
  if (isApplied) {
    return { cls: "applied", text: "✓ Applied" };
  }
  if (op.tier === "blue") {
    return { cls: "blue", text: "✓ Already Applied" };
  }
  if (op.tier === "green") {
    return { cls: "green", text: "✓ Exact Match" };
  }
  if (op.tier === "yellow") {
    return { cls: "yellow", text: "~ Near Match" };
  }
  if (op.score > 0 && !op.blocked) {
    return { cls: "red", text: "! Low Match" };
  }
  if (op.has_elision) {
    return { cls: "red", text: "✕ Blocked" };
  }
  return { cls: "red", text: "✕ No Match" };
}

function pushCandidateDiffRows(rows, cand) {
  (cand.context_before || []).forEach(function (d) {
    rows.push({
      kind: "line",
      type: "context",
      lineNo: d.old_line || "",
      text: d.text,
    });
  });
  (cand.diff || []).forEach(function (d) {
    rows.push({
      kind: "line",
      type: d.type,
      lineNo: d.type === "del" ? d.old_line : d.new_line || "",
      text: d.text,
    });
  });
  (cand.context_after || []).forEach(function (d) {
    rows.push({
      kind: "line",
      type: "context",
      lineNo: d.old_line || "",
      text: d.text,
    });
  });
}

function pairInlineLineDiff(oldText, newText) {
  var oldCp = Array.from(oldText || "");
  var newCp = Array.from(newText || "");
  var minLen = Math.min(oldCp.length, newCp.length);
  var prefix = 0;
  while (prefix < minLen && oldCp[prefix] === newCp[prefix]) {
    prefix++;
  }
  var suffix = 0;
  while (
    suffix < minLen - prefix &&
    oldCp[oldCp.length - 1 - suffix] === newCp[newCp.length - 1 - suffix]
  ) {
    suffix++;
  }
  if (prefix === 0 && suffix === 0) {
    return null;
  }
  function toSegments(cp) {
    var segs = [];
    if (prefix > 0) {
      segs.push({ text: cp.slice(0, prefix).join(""), changed: false });
    }
    var mid = cp.slice(prefix, cp.length - suffix).join("");
    if (mid.length > 0) {
      segs.push({ text: mid, changed: true });
    }
    if (suffix > 0) {
      segs.push({ text: cp.slice(cp.length - suffix).join(""), changed: false });
    }
    return segs;
  }
  return { oldSegs: toSegments(oldCp), newSegs: toSegments(newCp) };
}

function annotateInlineDiffs(rows) {
  var i = 0;
  while (i < rows.length) {
    if (rows[i].kind !== "line" || rows[i].type !== "del") {
      i++;
      continue;
    }
    var delStart = i;
    while (i < rows.length && rows[i].kind === "line" && rows[i].type === "del") {
      i++;
    }
    var delEnd = i;
    var addStart = i;
    while (i < rows.length && rows[i].kind === "line" && rows[i].type === "add") {
      i++;
    }
    var addEnd = i;
    var count = delEnd - delStart;
    if (count > 0 && count === addEnd - addStart) {
      for (var k = 0; k < count; k++) {
        var paired = pairInlineLineDiff(
          rows[delStart + k].text,
          rows[addStart + k].text,
        );
        if (paired) {
          rows[delStart + k].segments = paired.oldSegs;
          rows[addStart + k].segments = paired.newSegs;
        }
      }
    }
  }
  return rows;
}

function buildDiffRows(op, cand, cands) {
  var rows = [];
  if (op.kind === "replace_all" && cands.length > 1) {
    cands.forEach(function (c, idx) {
      rows.push({
        kind: "hunk",
        text:
          "Match #" + (idx + 1) + " (L" + c.start_line + "-" + c.end_line + ")",
      });
      pushCandidateDiffRows(rows, c);
    });
    return annotateInlineDiffs(rows);
  }

  if (cand && cand.diff) {
    pushCandidateDiffRows(rows, cand);
    return annotateInlineDiffs(rows);
  }

  if (op.find) {
    op.find.split("\n").forEach(function (line, idx) {
      rows.push({ kind: "line", type: "del", lineNo: idx + 1, text: line });
    });
  }
  if (op.replace) {
    op.replace.split("\n").forEach(function (line, idx) {
      rows.push({ kind: "line", type: "add", lineNo: idx + 1, text: line });
    });
  }
  return annotateInlineDiffs(rows);
}

function renderDiffRow(row) {
  if (row.kind === "hunk") {
    return '<div class="hunk-head">' + escapeHtml(row.text) + "</div>";
  }
  var prefix = row.type === "del" ? "- " : row.type === "add" ? "+ " : "  ";
  var contentHtml = "";
  if (row.segments) {
    contentHtml = row.segments
      .map(function (seg) {
        var safe = escapeHtml(seg.text);
        return seg.changed ? '<mark class="diff-hl">' + safe + "</mark>" : safe;
      })
      .join("");
  } else {
    contentHtml = escapeHtml(row.text);
  }
  return (
    '<div class="diff-line ' +
    row.type +
    '"><span class="diff-no">' +
    row.lineNo +
    "</span><span>" +
    prefix +
    contentHtml +
    "</span></div>"
  );
}

function renderDiffInner(op, rows, isExpanded) {
  var lineRows = rows.filter(function (r) {
    return r.kind === "line";
  });
  var totalLines = lineRows.length;

  if (rows.length <= COLLAPSE_THRESHOLD_LINES) {
    return (
      '<div class="diff-view"><div class="diff-lines">' +
      rows.map(renderDiffRow).join("") +
      "</div></div>"
    );
  }

  if (isExpanded) {
    return (
      '<div class="diff-view"><div class="diff-lines">' +
      rows.map(renderDiffRow).join("") +
      "</div></div>" +
      '<div class="diff-toggle-hint">Click code to collapse (' +
      totalLines +
      " lines)</div>"
    );
  }

  var headRows = rows.slice(0, COLLAPSED_HEAD_LINES);
  var tailRow =
    lineRows.length > 0 ? lineRows[lineRows.length - 1] : rows[rows.length - 1];
  var hiddenLines = Math.max(1, rows.length - COLLAPSED_HEAD_LINES - 1);

  return (
    '<div class="diff-view"><div class="diff-lines">' +
    headRows.map(renderDiffRow).join("") +
    '<div class="diff-ellipsis"><span>... ' +
    hiddenLines +
    " hidden line(s) — click code to expand ...</span></div>" +
    renderDiffRow(tailRow) +
    "</div></div>" +
    '<div class="diff-toggle-hint">Click code to expand (' +
    totalLines +
    " lines)</div>"
  );
}

function findOpById(opId) {
  if (!analysisData) return null;
  for (var i = 0; i < analysisData.operations.length; i++) {
    if (analysisData.operations[i].id === opId) {
      return analysisData.operations[i];
    }
  }
  return null;
}

function getRawMarkdownText(op) {
  if (!op) return "";
  if (op.raw_markdown) return op.raw_markdown;
  var parts = [];
  if (op.find) {
    parts.push("Find:\n" + op.find);
  }
  if (op.replace) {
    parts.push("Replace:\n" + op.replace);
  }
  return parts.join("\n\n");
}

function renderRawBody(op) {
  var rawText = getRawMarkdownText(op);
  return (
    '<div class="raw-container">' +
    '<div class="raw-head">' +
    "<span>Raw Markdown (this block)</span>" +
    '<button type="button" class="btn-copy-raw" data-id="' +
    op.id +
    '" onclick="copyRawMarkdown(this)">Copy Raw</button>' +
    "</div>" +
    '<pre class="raw-view"><code>' +
    escapeHtml(rawText) +
    "</code></pre>" +
    "</div>"
  );
}

function toggleRawView(btn) {
  var opId = btn.dataset.id;
  var op = findOpById(opId);
  if (!op) return;

  if (rawViewMap[opId]) {
    delete rawViewMap[opId];
  } else {
    rawViewMap[opId] = true;
  }

  var oldCard = btn.closest(".card");
  if (!oldCard || !oldCard.parentNode) {
    render();
    return;
  }
  var inGroup = oldCard.parentNode.classList.contains("file-group");
  var nextCard = buildCardElement(op, inGroup);
  oldCard.parentNode.replaceChild(nextCard, oldCard);
}

function copyTextFallback(text) {
  var ta = document.createElement("textarea");
  ta.value = text;
  ta.setAttribute("readonly", "");
  ta.style.position = "fixed";
  ta.style.top = "-9999px";
  ta.style.opacity = "0";
  document.body.appendChild(ta);
  ta.select();
  var ok = false;
  try {
    ok = document.execCommand("copy");
  } catch (e) {
    ok = false;
  }
  document.body.removeChild(ta);
  return ok;
}

function copyTextToClipboard(text, successMsg) {
  if (!text) return;
  if (navigator.clipboard && navigator.clipboard.writeText) {
    navigator.clipboard
      .writeText(text)
      .then(function () {
        showToast(successMsg, "ok");
      })
      .catch(function () {
        if (copyTextFallback(text)) {
          showToast(successMsg, "ok");
        } else {
          showToast("Clipboard copy failed in this browser.", "warn");
        }
      });
    return;
  }
  if (copyTextFallback(text)) {
    showToast(successMsg, "ok");
  } else {
    showToast("Clipboard API unavailable in this browser.", "warn");
  }
}

function copyRawMarkdown(btn) {
  var op = findOpById(btn.dataset.id);
  var rawText = getRawMarkdownText(op);
  if (!rawText) return;
  copyTextToClipboard(rawText, "Copied raw Markdown block to clipboard.");
}

function toggleCodeExpand(container, event) {
  if (suppressExpandClick) {
    suppressExpandClick = false;
    return;
  }
  var view = container.querySelector(".diff-view");
  if (
    view &&
    event &&
    event.target === view &&
    event.offsetY > view.clientHeight
  ) {
    return;
  }
  var sel = window.getSelection();
  if (sel && sel.toString().length > 0) {
    return;
  }
  var opId = container.dataset.opId;
  var op = findOpById(opId);
  if (!op) return;

  var cands = op.candidates || [];
  var candIdx = selectedCand[op.id] || 0;
  if (candIdx >= cands.length) candIdx = 0;
  var rows = buildDiffRows(op, cands[candIdx], cands);
  if (rows.length <= COLLAPSE_THRESHOLD_LINES) {
    return;
  }

  var nextExpanded = !expandedMap[opId];
  expandedMap[opId] = nextExpanded;
  container.classList.toggle("expanded", nextExpanded);
  container.innerHTML = renderDiffInner(op, rows, nextExpanded);
}

function onCandidateChange(sel) {
  selectedCand[sel.dataset.id] = parseInt(sel.value, 10) || 0;
  render();
}

function onCheckboxChange(cb) {
  if (cb.checked) {
    checkedMap[cb.dataset.id] = true;
  } else {
    delete checkedMap[cb.dataset.id];
  }
  updateApplyButtons();
}

function toggleSelectAll(shouldSelect) {
  getVisibleOps().forEach(function (op) {
    var isReady = !appliedMap[op.id] && !op.blocked && op.can_apply;
    if (!isReady) return;
    if (shouldSelect) {
      checkedMap[op.id] = true;
    } else {
      delete checkedMap[op.id];
    }
  });
  render();
}

function updateFilterUI() {
  var counts = computeTierCounts();
  var filters = [
    {
      id: "filterGreen",
      tier: "green",
      count: counts.green,
      label: "Exact Match",
    },
    {
      id: "filterYellow",
      tier: "yellow",
      count: counts.yellow,
      label: "Near Match",
    },
    {
      id: "filterBlue",
      tier: "blue",
      count: counts.blue,
      label: "Already Applied",
    },
    {
      id: "filterRed",
      tier: "red",
      count: counts.red,
      label: "No Match / Low",
    },
  ];

  var statusText = "All changes (" + counts.total + ")";
  if (counts.applied > 0) {
    statusText += " · " + counts.applied + " applied";
  }
  filters.forEach(function (f) {
    var btn = document.getElementById(f.id);
    var isActive = activeFilter === f.tier;
    btn.textContent = f.count;
    btn.classList.toggle("active", isActive);
    btn.setAttribute("aria-pressed", isActive ? "true" : "false");
    if (isActive) {
      statusText = "Showing " + f.label + " (" + f.count + ")";
    }
  });

  document.getElementById("filterStatus").textContent = statusText;
  document
    .getElementById("clearFilterBtn")
    .classList.toggle("is-hidden", !activeFilter);
}

function toggleApplyTier(tier) {
  applyTiers[tier] = !applyTiers[tier];
  updateApplyButtons();
}

function syncTierCheckUI(btnId, isChecked) {
  window.RetaApplyCommon.syncTierButton(btnId, isChecked);
}

function updateApplyButtons() {
  var selectedCount = 0;
  var tierReadyCount = 0;
  var redReadyCount = 0;
  var visibleEligible = 0;
  var visibleChecked = 0;

  syncTierCheckUI("tierPickGreen", applyTiers.green);
  syncTierCheckUI("tierPickYellow", applyTiers.yellow);
  syncTierCheckUI("tierPickRed", applyTiers.red);

  if (analysisData) {
    analysisData.operations.forEach(function (op) {
      var isReady = !appliedMap[op.id] && !op.blocked && op.can_apply;
      if (isReady && checkedMap[op.id]) {
        selectedCount++;
      }
      if (isReady && applyTiers[op.tier]) {
        tierReadyCount++;
        if (op.tier === "red") {
          redReadyCount++;
        }
      }
    });

    getVisibleOps().forEach(function (op) {
      var isReady = !appliedMap[op.id] && !op.blocked && op.can_apply;
      if (isReady) {
        visibleEligible++;
        if (checkedMap[op.id]) {
          visibleChecked++;
        }
      }
    });
  }

  var applyBtn = document.getElementById("applyTierBtn");
  applyBtn.textContent = "Apply (" + tierReadyCount + ")";
  applyBtn.disabled = isBusy || tierReadyCount === 0;
  applyBtn.classList.toggle("has-risk", applyTiers.red && redReadyCount > 0);

  var selBtn = document.getElementById("applySelectedBtn");
  selBtn.textContent = "Apply Selected (" + selectedCount + ")";
  selBtn.classList.toggle("is-hidden", selectedCount === 0);

  var undoBtn = document.getElementById("undoBtn");
  if (undoBtn) {
    undoBtn.disabled = isBusy || !analysisData || !analysisData.has_undo;
  }

  var redoBtn = document.getElementById("redoBtn");
  if (redoBtn) {
    redoBtn.disabled = isBusy || !analysisData || !analysisData.has_redo;
  }

  var selectAllCb = document.getElementById("selectAllCheckbox");
  selectAllCb.disabled = isBusy || visibleEligible === 0;
  selectAllCb.checked =
    visibleEligible > 0 && visibleChecked === visibleEligible;
  selectAllCb.indeterminate =
    visibleChecked > 0 && visibleChecked < visibleEligible;
}

function handleOpenClick(btn) {
  var absPath = btn.dataset.abs;
  var line = parseInt(btn.dataset.line, 10) || 1;
  if (!absPath) return;

  fetchJSON("/api/open", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ path: absPath, line: line, scope: "web" }),
  })
    .then(function (response) {
      if (response.ok) {
        showToast(response.message || "Opened in editor.", "ok");
      } else {
        showToast(response.warning || "Could not open in editor.", "warn");
      }
    })
    .catch(function (err) {
      showToast("Editor open failed: " + err.message, "err");
    });
}

function buildCardElement(op, inGroup) {
  var isApplied = !!appliedMap[op.id];
  var isRawOpen = !!rawViewMap[op.id];
  var card = document.createElement("section");
  card.className =
    "card " +
    (isApplied ? "applied" : op.tier) +
    (isRawOpen ? " is-raw-open" : "");

  var cands = op.candidates || [];
  var candIdx = selectedCand[op.id] || 0;
  if (candIdx >= cands.length) candIdx = 0;
  var cand = cands[candIdx];
  var line = cand ? cand.start_line : 1;

  var isDisabled = isBusy || isApplied || op.blocked || !op.can_apply;
  var isChecked =
    !(isApplied || op.blocked || !op.can_apply) && !!checkedMap[op.id];

  var badge = getTierBadge(op, isApplied);
  var tierHtml =
    '<span class="tier-pill ' + badge.cls + '">' + badge.text + "</span>";
  var scoreHtml =
    !isApplied && op.tier !== "blue" && op.score > 0
      ? '<span class="score-label">' + op.score + "%</span>"
      : "";
  var scopeTag =
    cand && cand.scope_name
      ? '<span class="tag">' + escapeHtml(cand.scope_name) + "</span>"
      : "";
  var langTag =
    op.language && op.language !== "plaintext"
      ? '<span class="tag">' + escapeHtml(op.language) + "</span>"
      : "";
  var kindTag =
    '<span class="tag">' + escapeHtml(op.kind.replace(/_/g, " ")) + "</span>";
  var newFileTag =
    !isApplied && !op.file_exists && op.kind === "write_file"
      ? '<span class="tag">new file</span>'
      : "";

  var pathLabel = inGroup
    ? "L" + line
    : (op.file_path || "(unknown)") + ":" + line;
  var pathHtml = op.abs_path
    ? '<button type="button" class="path-link" data-abs="' +
      escapeHtml(op.abs_path) +
      '" data-line="' +
      line +
      '" onclick="handleOpenClick(this)">' +
      escapeHtml(pathLabel) +
      "</button>"
    : "<span>" + escapeHtml(op.file_path || "(unknown)") + "</span>";

  var selectorHtml = "";
  if (!isApplied && cands.length > 1 && op.kind !== "replace_all") {
    selectorHtml =
      '<span class="pick-label">Pick line:</span>' +
      '<select class="cand-select needs-pick" data-id="' +
      op.id +
      '" onchange="onCandidateChange(this)">' +
      cands
        .map(function (c, idx) {
          var scope = c.scope_name ? " [" + c.scope_name + "]" : "";
          return (
            '<option value="' +
            idx +
            '"' +
            (idx === candIdx ? " selected" : "") +
            ">#" +
            (idx + 1) +
            " L" +
            c.start_line +
            "-" +
            c.end_line +
            escapeHtml(scope) +
            "</option>"
          );
        })
        .join("") +
      "</select>";
  }

  var warnHtml = "";
  if (op.warnings && op.warnings.length > 0 && !isApplied) {
    warnHtml =
      '<div class="card-warn">' +
      op.warnings.map(escapeHtml).join(" | ") +
      "</div>";
  }

  var reasonText = isApplied
    ? "Applied successfully (click Undo to revert)."
    : op.reason;
  var metaHtml = reasonText
    ? '<div class="card-meta">' + escapeHtml(reasonText) + "</div>"
    : "";

  var diffHtml = "";
  var rawText = getRawMarkdownText(op);
  if (isRawOpen && rawText) {
    diffHtml = renderRawBody(op);
  } else if (!isApplied) {
    var rows = buildDiffRows(op, cand, cands);
    if (rows.length > 0) {
      var isCollapsible = rows.length > COLLAPSE_THRESHOLD_LINES;
      var isExpanded = !!expandedMap[op.id];
      var cls =
        "diff-container" +
        (isCollapsible ? " is-collapsible" : "") +
        (isExpanded ? " expanded" : "");
      var clickAttr = isCollapsible
        ? ' onclick="toggleCodeExpand(this, event)"'
        : "";
      diffHtml =
        '<div class="' +
        cls +
        '" data-op-id="' +
        op.id +
        '"' +
        clickAttr +
        ">" +
        renderDiffInner(op, rows, isExpanded) +
        "</div>";
    }
  }

  var oldCodeText = getOldCodeText(op, cand);
  var newCodeText = getNewCodeText(op);
  var copyOldHtml =
    '<button type="button" class="btn-copy-old" data-id="' +
    op.id +
    '" onclick="copyOldCode(this)"' +
    (oldCodeText ? "" : " disabled") +
    ' title="' +
    (oldCodeText ? "Copy old code to clipboard" : "No old code available") +
    '">Copy Old</button>';
  var copyNewHtml =
    '<button type="button" class="btn-copy-new" data-id="' +
    op.id +
    '" onclick="copyNewCode(this)"' +
    (newCodeText ? "" : " disabled") +
    ' title="' +
    (newCodeText ? "Copy new code to clipboard" : "No new code available") +
    '">Copy New</button>';

  var rawBtnHtml = rawText
    ? '<button type="button" class="btn-raw-code' +
      (isRawOpen ? " active" : "") +
      '" data-id="' +
      op.id +
      '" onclick="toggleRawView(this)" title="View pasted raw Markdown for this block" aria-pressed="' +
      (isRawOpen ? "true" : "false") +
      '">Raw</button>'
    : "";

  card.innerHTML =
    '<div class="card-head">' +
    '<div class="card-left">' +
    tierHtml +
    scoreHtml +
    '<span class="card-path">' +
    pathHtml +
    "</span>" +
    langTag +
    kindTag +
    newFileTag +
    scopeTag +
    "</div>" +
    '<div class="card-right">' +
    selectorHtml +
    copyOldHtml +
    copyNewHtml +
    rawBtnHtml +
    '<button type="button" class="btn-apply-one" data-id="' +
    op.id +
    '" onclick="applySingle(this)" ' +
    (isDisabled ? "disabled" : "") +
    ">Apply Now</button>" +
    '<input type="checkbox" class="op-checkbox" id="check-' +
    op.id +
    '" data-id="' +
    op.id +
    '" onchange="onCheckboxChange(this)" ' +
    (isChecked ? "checked" : "") +
    " " +
    (isDisabled ? "disabled" : "") +
    ">" +
    "</div>" +
    "</div>" +
    warnHtml +
    metaHtml +
    diffHtml;

  return card;
}

function getCardActiveCandidate(op) {
  if (!op || !op.candidates || op.candidates.length === 0) return null;
  var candIdx = selectedCand[op.id] || 0;
  if (candIdx >= op.candidates.length) candIdx = 0;
  return op.candidates[candIdx];
}

function getOldCodeText(op, cand) {
  if (!op) return "";
  var isApplied = !!appliedMap[op.id];
  if (!isApplied && op.tier !== "blue" && cand && cand.matched_text) {
    return cand.matched_text;
  }
  if (op.find) {
    return op.find;
  }
  if (
    op.kind === "write_file" &&
    op.tier === "blue" &&
    cand &&
    cand.matched_text
  ) {
    return cand.matched_text;
  }
  return "";
}

function getNewCodeText(op) {
  if (!op) return "";
  return op.replace || "";
}

function copyOldCode(btn) {
  var op = findOpById(btn.dataset.id);
  var text = getOldCodeText(op, getCardActiveCandidate(op));
  if (!text) return;
  copyTextToClipboard(text, "Copied old code to clipboard.");
}

function copyNewCode(btn) {
  var op = findOpById(btn.dataset.id);
  var text = getNewCodeText(op);
  if (!text) return;
  copyTextToClipboard(text, "Copied new code to clipboard.");
}

function render() {
  if (!analysisData) {
    return;
  }
  document.getElementById("workspaceRoot").textContent =
    analysisData.root || "";
  updateInputMeta();
  updateFilterUI();

  var container = document.getElementById("cardsList");
  container.innerHTML = "";

  var visibleOps = getVisibleOps();
  if (visibleOps.length === 0) {
    var empty = document.createElement("div");
    empty.className = "empty-state";
    empty.textContent =
      analysisData.operations.length === 0
        ? "No edit blocks detected yet. Paste AI output above or load from clipboard."
        : "No operations match the selected filter.";
    container.appendChild(empty);
    updateApplyButtons();
    return;
  }

  var fileCounts = {};
  visibleOps.forEach(function (op) {
    var key = op.file_path || "";
    fileCounts[key] = (fileCounts[key] || 0) + 1;
  });

  var idx = 0;
  while (idx < visibleOps.length) {
    var first = visibleOps[idx];
    var fileKey = first.file_path || "";
    var runEnd = idx + 1;
    while (
      runEnd < visibleOps.length &&
      (visibleOps[runEnd].file_path || "") === fileKey
    ) {
      runEnd++;
    }
    var runLen = runEnd - idx;

    if (runLen > 1 || (fileKey !== "" && fileCounts[fileKey] > 1)) {
      var group = document.createElement("section");
      group.className = "file-group";

      var head = document.createElement("div");
      head.className = "file-group-head";
      var firstAbs = first.abs_path || "";
      var pathAction = firstAbs
        ? '<button type="button" class="path-link" data-abs="' +
          escapeHtml(firstAbs) +
          '" data-line="1" onclick="handleOpenClick(this)">' +
          escapeHtml(fileKey) +
          "</button>"
        : '<span class="card-path">' +
          escapeHtml(fileKey || "(unknown)") +
          "</span>";
      head.innerHTML =
        pathAction +
        '<span class="file-group-count">' +
        runLen +
        " edit(s)</span>";
      group.appendChild(head);

      for (var j = idx; j < runEnd; j++) {
        group.appendChild(buildCardElement(visibleOps[j], true));
      }
      container.appendChild(group);
    } else {
      container.appendChild(buildCardElement(first, false));
    }
    idx = runEnd;
  }

  updateApplyButtons();
}

function applySingle(btn) {
  if (isBusy) return;
  var opId = btn.dataset.id;
  var op = findOpById(opId);
  var selected = {};
  selected[opId] = selectedCand[opId] || 0;
  if (op && op.tier === "red") {
    openForceModal(selected, [op], 0, 0);
    return;
  }
  sendApply(selected, btn, "Applying...");
}

function openForceModal(targets, redOps, nonRedCount, blockedRedCount) {
  forceModal.open(
    targets,
    redOps,
    nonRedCount,
    blockedRedCount,
    "You are about to force-apply",
  );
}

function closeForceModal() {
  forceModal.close();
}

function onModalBackdropClick(event) {
  forceModal.onBackdrop(event);
}

function confirmForceApply() {
  if (isBusy) return;
  var targets = forceModal.consumeTargets();
  if (!targets) return;
  sendApply(targets, document.getElementById("applyTierBtn"), "Applying...");
}

function handleTierApplyClick() {
  if (isBusy || !analysisData) return;
  window.RetaApplyCommon.runTierApplyPlan({
    operations: analysisData.operations,
    appliedMap: appliedMap,
    activeTiers: applyTiers,
    selectedCand: selectedCand,
    blockedMsg: "Unmatched/blocked Red items cannot be applied automatically.",
    emptyMsg: "No ready operations in the ticked tiers.",
    onWarn: function (msg) {
      showToast(msg, "warn");
    },
    onForce: function (plan) {
      openForceModal(
        plan.targets,
        plan.redOps,
        plan.nonRedCount,
        plan.blockedRedCount,
      );
    },
    onExecute: function (targets) {
      sendApply(targets, document.getElementById("applyTierBtn"), "Applying...");
    },
  });
}

function applySelected() {
  if (isBusy || !analysisData) return;
  var selected = {};
  var redOps = [];
  var nonRedCount = 0;
  analysisData.operations.forEach(function (op) {
    if (
      !appliedMap[op.id] &&
      !op.blocked &&
      op.can_apply &&
      checkedMap[op.id]
    ) {
      selected[op.id] = selectedCand[op.id] || 0;
      if (op.tier === "red") {
        redOps.push(op);
      } else {
        nonRedCount++;
      }
    }
  });
  if (redOps.length > 0) {
    openForceModal(selected, redOps, nonRedCount, 0);
    return;
  }
  sendApply(
    selected,
    document.getElementById("applySelectedBtn"),
    "Applying...",
  );
}

function sendApply(selected, triggerBtn, busyLabel) {
  if (Object.keys(selected).length === 0) {
    showToast("No changes selected to apply.", "warn");
    return;
  }
  setBusy(true, triggerBtn, busyLabel);
  window.RetaApplyCommon.submitApply({
    token: token,
    selected: selected,
    scope: "web",
    appliedMap: appliedMap,
    checkedMap: checkedMap,
  })
    .then(function (result) {
      appliedMap = result.appliedMap;
      analysisData = result.response.analysis;
      setBusy(false);
      showToast(result.toast.message, result.toast.variant);
    })
    .catch(function (err) {
      setBusy(false);
      showToast("Apply failed: " + err.message, "err");
    });
}

function runHistoryAction(action, btnId, busyLabel, errPrefix) {
  if (isBusy) return;
  setBusy(true, document.getElementById(btnId), busyLabel);
  window.RetaApplyCommon.submitHistoryStep({
    token: token,
    action: action,
    scope: "web",
    appliedMap: appliedMap,
    checkedMap: checkedMap,
  })
    .then(function (result) {
      appliedMap = result.appliedMap;
      analysisData = result.response.analysis;
      setBusy(false);
      showToast(result.toast.message, result.toast.variant);
    })
    .catch(function (err) {
      setBusy(false);
      showToast(errPrefix + ": " + err.message, "err");
    });
}

function undo() {
  runHistoryAction("undo", "undoBtn", "Undoing...", "Undo failed");
}

function redo() {
  runHistoryAction("redo", "redoBtn", "Redoing...", "Redo failed");
}

function closeEventStream() {
  if (eventSource) {
    eventSource.close();
    eventSource = null;
  }
}

function connectEventStream() {
  if (!token || typeof EventSource === "undefined" || isExplicitClose) {
    return;
  }
  closeEventStream();
  var url =
    "/api/events?scope=web&client_id=" +
    encodeURIComponent(clientId) +
    "&token=" +
    encodeURIComponent(token);
  eventSource = new EventSource(url);
  eventSource.addEventListener("shutdown", function () {
    closeEventStream();
  });
}

function closeSession() {
  isExplicitClose = true;
  closeEventStream();
  fetchJSON("/api/close?client_id=" + encodeURIComponent(clientId), {
    method: "POST",
  })
    .then(function () {
      document.body.innerHTML =
        '<div style="padding:48px;text-align:center;color:#c9d1d9;font-family:sans-serif;"><h2>Session closed</h2><p style="color:#8b949e;margin-top:8px;">You can close this browser tab.</p></div>';
    })
    .catch(function (err) {
      isExplicitClose = false;
      connectEventStream();
      showToast("Close failed: " + err.message, "err");
    });
}

document.addEventListener("keydown", function (e) {
  if (
    (e.ctrlKey || e.metaKey) &&
    e.key === "Enter" &&
    document.activeElement &&
    document.activeElement.id === "markdownInput"
  ) {
    e.preventDefault();
    reanalyze(true);
    return;
  }
  if (e.key === "Escape") {
    var modal = document.getElementById("forceModal");
    if (modal && !modal.classList.contains("is-hidden")) {
      closeForceModal();
      return;
    }
    if (activeFilter !== null) {
      clearTierFilter();
      return;
    }
    if (Object.keys(expandedMap).length > 0) {
      expandedMap = {};
      render();
    }
  }
});

function stopDragScroll() {
  dragScrollState.container = null;
  dragScrollState.hasDragged = false;
  dragScrollState.speedX = 0;
  if (dragScrollState.rafId) {
    cancelAnimationFrame(dragScrollState.rafId);
    dragScrollState.rafId = 0;
  }
}

function stepDragScroll() {
  var el = dragScrollState.container;
  if (!el || dragScrollState.speedX === 0) {
    dragScrollState.rafId = 0;
    return;
  }
  el.scrollLeft += dragScrollState.speedX;
  dragScrollState.rafId = requestAnimationFrame(stepDragScroll);
}

document.addEventListener(
  "wheel",
  function (e) {
    if (!e.shiftKey || e.deltaY === 0 || e.deltaX !== 0) {
      return;
    }
    var target =
      e.target && e.target.closest ? e.target.closest(".diff-view") : null;
    if (!target || target.scrollWidth <= target.clientWidth) {
      return;
    }
    var delta = e.deltaY;
    if (e.deltaMode === 1) {
      delta *= WHEEL_LINE_HEIGHT_PX;
    } else if (e.deltaMode === 2) {
      delta *= target.clientWidth;
    }
    target.scrollLeft += delta;
    e.preventDefault();
  },
  { passive: false },
);

document.addEventListener("mousedown", function (e) {
  if (e.button !== 0) {
    return;
  }
  var target =
    e.target && e.target.closest ? e.target.closest(".diff-view") : null;
  if (!target || target.scrollWidth <= target.clientWidth) {
    stopDragScroll();
    return;
  }
  if (e.target === target && e.offsetY > target.clientHeight) {
    suppressExpandClick = true;
    stopDragScroll();
    return;
  }
  suppressExpandClick = false;
  dragScrollState.container = target;
  dragScrollState.startX = e.clientX;
  dragScrollState.hasDragged = false;
  dragScrollState.speedX = 0;
});

document.addEventListener("mousemove", function (e) {
  var el = dragScrollState.container;
  if (!el) {
    return;
  }
  if ((e.buttons & 1) === 0) {
    stopDragScroll();
    return;
  }
  if (
    !dragScrollState.hasDragged &&
    Math.abs(e.clientX - dragScrollState.startX) < DRAG_THRESHOLD_PX
  ) {
    return;
  }
  dragScrollState.hasDragged = true;

  var rect = el.getBoundingClientRect();
  var speed = 0;
  if (e.clientX > rect.right - SELECTION_SCROLL_EDGE_PX) {
    var overRight = e.clientX - (rect.right - SELECTION_SCROLL_EDGE_PX);
    speed = Math.min(
      SELECTION_SCROLL_MAX_STEP_PX,
      Math.max(
        SELECTION_SCROLL_MIN_STEP_PX,
        Math.round(overRight / SELECTION_SCROLL_DIVISOR),
      ),
    );
  } else if (e.clientX < rect.left + SELECTION_SCROLL_EDGE_PX) {
    var overLeft = rect.left + SELECTION_SCROLL_EDGE_PX - e.clientX;
    speed = -Math.min(
      SELECTION_SCROLL_MAX_STEP_PX,
      Math.max(
        SELECTION_SCROLL_MIN_STEP_PX,
        Math.round(overLeft / SELECTION_SCROLL_DIVISOR),
      ),
    );
  }

  dragScrollState.speedX = speed;
  if (speed !== 0 && !dragScrollState.rafId) {
    dragScrollState.rafId = requestAnimationFrame(stepDragScroll);
  }
});

document.addEventListener("mouseup", function () {
  stopDragScroll();
  if (suppressExpandClick) {
    setTimeout(function () {
      suppressExpandClick = false;
    }, 0);
  }
});

window.addEventListener("blur", stopDragScroll);

window.addEventListener("pagehide", function () {
  closeEventStream();
  if (isExplicitClose || !token || !navigator.sendBeacon) {
    return;
  }
  navigator.sendBeacon(
    "/api/close?beacon=1&client_id=" +
      encodeURIComponent(clientId) +
      "&token=" +
      encodeURIComponent(token),
  );
});

window.addEventListener("DOMContentLoaded", function () {
  connectEventStream();
  var input = document.getElementById("markdownInput");
  if (input) {
    input.addEventListener("dragover", function (e) {
      e.preventDefault();
      input.classList.add("is-dragover");
    });
    input.addEventListener("dragleave", function () {
      input.classList.remove("is-dragover");
    });
    input.addEventListener("drop", function (e) {
      e.preventDefault();
      input.classList.remove("is-dragover");
      var files = e.dataTransfer && e.dataTransfer.files;
      if (!files || files.length === 0) return;
      recordInputSnapshot(input.value);
      var reader = new FileReader();
      reader.onload = function (ev) {
        var nextText = String(ev.target.result || "");
        input.value = nextText;
        recordInputSnapshot(nextText);
        updateInputMeta();
        reanalyze(true);
      };
      reader.readAsText(files[0]);
    });
  }
  updateInputMeta();
  updateInputHistoryButtons();
  loadInitialAnalysis();
});

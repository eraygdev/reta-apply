var HUD_POLL_MS = 500;
var HUD_AUTO_DISMISS_MS = 5000;
var HUD_COUNTDOWN_STEP_MS = 100;
var MS_PER_SECOND = 1000;
var HUD_STORAGE_SIZE_KEY = "reta_hud_size";
var HUD_DIMENSIONS = {
  sm: { width: 360, height: 195 },
  md: { width: 460, height: 240 },
  lg: { width: 580, height: 300 },
};

var token = window.RetaApplyCommon.getSessionToken();
var hudAnalysis = null;
var hudTiers = { green: true, yellow: false, red: false };
var hudAppliedMap = {};
var hudMarkdownHash = "";
var hudGeneration = 0;
var hudTimerGen = 0;
var hudStateEpoch = 0;
var hudPollTimer = null;
var hudEventSource = null;
var hudBusy = false;
var hudForceModal = window.RetaApplyCommon.createForceModalController({
  modalId: "hudForceModal",
  bodyId: "hudForceBody",
  confirmBtnId: "hudConfirmForceBtn",
});
var autoDismissTimer = null;
var autoDismissInterval = null;
var autoDismissDeadline = 0;
var isAutoDismissCanceled = false;
var isDismissed = false;
var isSuperseded = false;
var isHUDInitialized = false;

function hudFetch(url, opts) {
  return window.RetaApplyCommon.fetchJSON(token, url, opts);
}

function showHUDToast(msg, variant) {
  window.RetaApplyCommon.showToastElement(
    "hudToast",
    msg,
    "hud-toast " + (variant || "ok"),
  );
}

function hideHUDToast() {
  var el = document.getElementById("hudToast");
  if (el) {
    el.className = "hud-toast is-hidden";
  }
}

var escapeHUDHtml = window.RetaApplyCommon.escapeHtml;

function setHUDSize(size, skipPersist) {
  if (!HUD_DIMENSIONS[size]) {
    size = "md";
  }
  document.body.classList.remove("size-sm", "size-md", "size-lg");
  document.body.classList.add("size-" + size);

  ["sm", "md", "lg"].forEach(function (key) {
    var btn = document.getElementById(
      "sizeBtn" + key.charAt(0).toUpperCase() + key.slice(1),
    );
    if (btn) {
      btn.classList.toggle("active", key === size);
    }
  });

  var dims = HUD_DIMENSIONS[size];
  try {
    window.resizeTo(dims.width, dims.height);
  } catch (e) {}

  if (!skipPersist) {
    try {
      localStorage.setItem(HUD_STORAGE_SIZE_KEY, size);
    } catch (e) {}
    hudFetch("/api/hud/size", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ size: size }),
    }).catch(function () {});
  }
}

function restoreHUDSize(serverPreset) {
  var saved = "";
  try {
    saved = localStorage.getItem(HUD_STORAGE_SIZE_KEY) || "";
  } catch (e) {}
  var target = HUD_DIMENSIONS[saved]
    ? saved
    : HUD_DIMENSIONS[serverPreset]
      ? serverPreset
      : "md";
  setHUDSize(target, saved === serverPreset);
}

function toggleHUDTier(tier) {
  hudTiers[tier] = !hudTiers[tier];
  renderHUD();
}

function syncHUDCircle(btnId, countId, isChecked, count) {
  window.RetaApplyCommon.syncTierButton(btnId, isChecked, countId, count);
}

function renderHUDProject(state) {
  var single = document.getElementById("hudProjectSingle");
  var select = document.getElementById("hudProjectSelect");
  var list = state.open_projects || [];

  if (list.length > 1) {
    single.classList.add("is-hidden");
    select.classList.remove("is-hidden");
    select.innerHTML = list
      .map(function (p) {
        return (
          '<option value="' +
          escapeHUDHtml(p.root) +
          '"' +
          (p.root === state.root ? " selected" : "") +
          ">" +
          escapeHUDHtml(p.name) +
          "</option>"
        );
      })
      .join("");
    return;
  }

  select.classList.add("is-hidden");
  single.classList.remove("is-hidden");
  single.textContent = state.project_name || "";
}

function renderHUD() {
  if (!hudAnalysis) return;

  var counts = { green: 0, yellow: 0, red: 0, blue: 0, ready: 0, redReady: 0 };
  (hudAnalysis.operations || []).forEach(function (op) {
    if (hudAppliedMap[op.id]) return;
    if (Object.prototype.hasOwnProperty.call(counts, op.tier)) {
      counts[op.tier]++;
    }
    if (!op.blocked && op.can_apply && hudTiers[op.tier]) {
      counts.ready++;
      if (op.tier === "red") {
        counts.redReady++;
      }
    }
  });

  syncHUDCircle("hudPickGreen", "hudCountGreen", hudTiers.green, counts.green);
  syncHUDCircle(
    "hudPickYellow",
    "hudCountYellow",
    hudTiers.yellow,
    counts.yellow,
  );
  syncHUDCircle("hudPickRed", "hudCountRed", hudTiers.red, counts.red);

  var applyBtn = document.getElementById("hudApplyBtn");
  applyBtn.textContent = "Apply (" + counts.ready + ")";
  applyBtn.disabled = hudBusy || counts.ready === 0;
  applyBtn.classList.toggle("has-risk", hudTiers.red && counts.redReady > 0);

  var status =
    counts.green +
    " exact · " +
    counts.yellow +
    " near · " +
    counts.red +
    " low" +
    (counts.blue > 0 ? " · " + counts.blue + " already" : "");
  document.getElementById("hudStatusText").textContent = status;

  var showHistoryControls = !!(hudAnalysis.has_undo || hudAnalysis.has_redo);
  var undoBtn = document.getElementById("hudUndoBtn");
  undoBtn.classList.toggle("is-hidden", !showHistoryControls);
  undoBtn.disabled = hudBusy || !hudAnalysis.has_undo;

  var redoBtn = document.getElementById("hudRedoBtn");
  redoBtn.classList.toggle("is-hidden", !showHistoryControls);
  redoBtn.disabled = hudBusy || !hudAnalysis.has_redo;
}

function closeHUDEventStream() {
  if (hudEventSource) {
    hudEventSource.close();
    hudEventSource = null;
  }
}

function connectHUDEventStream(gen) {
  if (
    !token ||
    typeof EventSource === "undefined" ||
    isDismissed ||
    isSuperseded
  ) {
    return;
  }
  closeHUDEventStream();
  var url =
    "/api/events?scope=hud&gen=" +
    encodeURIComponent(String(gen || 0)) +
    "&token=" +
    encodeURIComponent(token);
  hudEventSource = new EventSource(url);
  hudEventSource.addEventListener("shutdown", function () {
    closeHUDEventStream();
  });
}

function clearHUDPollTimer() {
  if (hudPollTimer) {
    clearInterval(hudPollTimer);
    hudPollTimer = null;
  }
}

function renderClosedOverlay(title, subtitle) {
  var shell = document.querySelector(".hud-shell");
  if (!shell) return;
  shell.innerHTML =
    '<div class="hud-card hud-closed-card">' +
    '<div class="hud-closed-title">' +
    escapeHUDHtml(title) +
    "</div>" +
    '<div class="hud-closed-sub">' +
    escapeHUDHtml(subtitle) +
    "</div>" +
    "</div>";
}

function supersededCloseHUD() {
  isSuperseded = true;
  isDismissed = true;
  closeHUDEventStream();
  cancelAutoDismiss();
  clearHUDPollTimer();
  window.close();
  renderClosedOverlay("HUD moved to newer window", "You can close this tab.");
}

function loadHUDState() {
  if (hudBusy || isDismissed || isSuperseded) return;
  var reqEpoch = hudStateEpoch;
  var url = "/api/hud/state";
  if (isHUDInitialized && hudGeneration > 0) {
    url += "?gen=" + encodeURIComponent(String(hudGeneration));
  }
  hudFetch(url)
    .then(function (data) {
      if (isDismissed || isSuperseded || hudBusy || reqEpoch !== hudStateEpoch) return;
      var shouldInit = !isHUDInitialized;
      if (shouldInit) {
        isHUDInitialized = true;
        hudGeneration = data.generation || 0;
        hudTimerGen = data.timer_gen || 0;
        connectHUDEventStream(hudGeneration);
      } else {
        if (
          hudGeneration > 0 &&
          data.generation &&
          data.generation !== hudGeneration
        ) {
          supersededCloseHUD();
          return;
        }
        if (data.timer_gen && data.timer_gen !== hudTimerGen) {
          hudTimerGen = data.timer_gen;
          if (!isAutoDismissCanceled) {
            resetAutoDismissTimer();
          }
        }
      }

      var prevRoot = hudAnalysis ? hudAnalysis.root : "";
      var prevHash = hudMarkdownHash;
      hudMarkdownHash = data.markdown_hash || "";
      hudAnalysis = data.analysis;

      if (
        prevRoot &&
        hudAnalysis &&
        (prevRoot !== hudAnalysis.root ||
          (prevHash && hudMarkdownHash && prevHash !== hudMarkdownHash))
      ) {
        hudAppliedMap = {};
        hideHUDToast();
        closeHUDForceModal();
      }
      if (shouldInit) {
        if (data.dimensions) {
          HUD_DIMENSIONS = data.dimensions;
        }
        restoreHUDSize(data.size_preset || "md");
      }
      renderHUDProject(data);
      renderHUD();
    })
    .catch(function () {});
}

function onHUDProjectChange(sel) {
  if (hudBusy) return;
  hudBusy = true;
  hudStateEpoch++;
  renderHUD();
  hudFetch("/api/hud/project", {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ root: sel.value }),
  })
    .then(function (data) {
      hudAppliedMap = {};
      hudAnalysis = data.analysis;
      hudBusy = false;
      renderHUD();
    })
    .catch(function (err) {
      hudBusy = false;
      renderHUD();
      showHUDToast("Project switch failed: " + err.message, "err");
    });
}

function openHUDForceModal(targets, redOps, nonRedCount, blockedRedCount) {
  hudForceModal.open(
    targets,
    redOps,
    nonRedCount,
    blockedRedCount,
    "Force-apply",
  );
}

function closeHUDForceModal() {
  hudForceModal.close();
}

function onHUDModalBackdrop(event) {
  hudForceModal.onBackdrop(event);
}

function confirmHUDForceApply() {
  if (hudBusy) return;
  var targets = hudForceModal.consumeTargets();
  if (!targets) return;
  executeHUDApply(targets);
}

function handleHUDApply() {
  if (hudBusy || !hudAnalysis) return;
  window.RetaApplyCommon.runTierApplyPlan({
    operations: hudAnalysis.operations,
    appliedMap: hudAppliedMap,
    activeTiers: hudTiers,
    selectedCand: null,
    blockedMsg: "Blocked Red items cannot be auto-applied.",
    emptyMsg: "No ready operations in selected tiers.",
    onWarn: function (msg) {
      showHUDToast(msg, "warn");
    },
    onForce: function (plan) {
      openHUDForceModal(
        plan.targets,
        plan.redOps,
        plan.nonRedCount,
        plan.blockedRedCount,
      );
    },
    onExecute: executeHUDApply,
  });
}

function executeHUDApply(selected) {
  hudBusy = true;
  hudStateEpoch++;
  renderHUD();
  window.RetaApplyCommon.submitApply({
    token: token,
    selected: selected,
    scope: "hud",
    appliedMap: hudAppliedMap,
  })
    .then(function (result) {
      hudAppliedMap = result.appliedMap;
      hudAnalysis = result.response.analysis;
      hudBusy = false;
      renderHUD();
      showHUDToast(result.toast.message, result.toast.variant);
    })
    .catch(function (err) {
      hudBusy = false;
      renderHUD();
      showHUDToast("Apply failed: " + err.message, "err");
    });
}

function runHUDHistoryAction(action, errPrefix) {
  if (hudBusy) return;
  hudBusy = true;
  hudStateEpoch++;
  renderHUD();
  window.RetaApplyCommon.submitHistoryStep({
    token: token,
    action: action,
    scope: "hud",
    appliedMap: hudAppliedMap,
  })
    .then(function (result) {
      hudAppliedMap = result.appliedMap;
      hudAnalysis = result.response.analysis;
      hudBusy = false;
      renderHUD();
      showHUDToast(result.toast.message, result.toast.variant);
    })
    .catch(function (err) {
      hudBusy = false;
      renderHUD();
      showHUDToast(errPrefix + ": " + err.message, "err");
    });
}

function undoHUD() {
  runHUDHistoryAction("undo", "Undo failed");
}

function redoHUD() {
  runHUDHistoryAction("redo", "Redo failed");
}

function openFullUI() {
  hudFetch("/api/hud/open-full", { method: "POST" }).catch(function () {});
}

function dismissHUD() {
  if (isDismissed) {
    closeHUDEventStream();
    clearHUDPollTimer();
    window.close();
    return;
  }
  isDismissed = true;
  closeHUDEventStream();
  cancelAutoDismiss();
  clearHUDPollTimer();
  var params = [];
  if (hudMarkdownHash) {
    params.push("hash=" + encodeURIComponent(hudMarkdownHash));
  }
  if (hudGeneration > 0) {
    params.push("gen=" + encodeURIComponent(String(hudGeneration)));
  }
  var dismissURL = "/api/hud/dismiss" + (params.length ? "?" + params.join("&") : "");
  hudFetch(dismissURL, { method: "POST" })
    .catch(function () {})
    .finally(function () {
      window.close();
      renderClosedOverlay("HUD dismissed", "You can close this tab.");
    });
}

function updateCountdownUI(remainingMs) {
  var track = document.getElementById("hudTimerTrack");
  var fill = document.getElementById("hudTimerFill");
  var badge = document.getElementById("hudCountdown");
  var clamped = Math.max(0, Math.min(HUD_AUTO_DISMISS_MS, remainingMs));
  var ratio = clamped / HUD_AUTO_DISMISS_MS;
  var secs = remainingMs <= 0 ? 0 : Math.max(1, Math.ceil(clamped / MS_PER_SECOND));
  if (track) {
    track.classList.remove("is-hidden");
  }
  if (fill) {
    fill.style.transform = "scaleX(" + ratio.toFixed(4) + ")";
  }
  if (badge) {
    badge.classList.remove("is-hidden", "is-paused");
    badge.textContent = secs + "s";
  }
}

function stopCountdownTimers() {
  if (autoDismissTimer) {
    clearTimeout(autoDismissTimer);
    autoDismissTimer = null;
  }
  if (autoDismissInterval) {
    clearInterval(autoDismissInterval);
    autoDismissInterval = null;
  }
}

function cancelAutoDismiss() {
  if (isAutoDismissCanceled) return;
  isAutoDismissCanceled = true;
  stopCountdownTimers();
  var track = document.getElementById("hudTimerTrack");
  if (track) {
    track.classList.add("is-hidden");
  }
  var badge = document.getElementById("hudCountdown");
  if (badge) {
    badge.classList.remove("is-hidden");
    badge.classList.add("is-paused");
    badge.textContent = "⏸";
  }
}

function resetAutoDismissTimer() {
  stopCountdownTimers();
  isAutoDismissCanceled = false;
  autoDismissDeadline = Date.now() + HUD_AUTO_DISMISS_MS;
  updateCountdownUI(HUD_AUTO_DISMISS_MS);

  autoDismissInterval = setInterval(function () {
    if (isAutoDismissCanceled || isDismissed) return;
    updateCountdownUI(autoDismissDeadline - Date.now());
  }, HUD_COUNTDOWN_STEP_MS);

  autoDismissTimer = setTimeout(function () {
    updateCountdownUI(0);
    dismissHUD();
  }, HUD_AUTO_DISMISS_MS);
}

function onHUDInteraction() {
  if (isAutoDismissCanceled || isDismissed) return;
  cancelAutoDismiss();
}

["pointerdown", "mousedown", "keydown", "wheel", "change"].forEach(
  function (evtName) {
    document.addEventListener(evtName, onHUDInteraction, { passive: true });
  },
);

document.addEventListener("keydown", function (e) {
  if (e.key === "Escape") {
    var modal = document.getElementById("hudForceModal");
    if (modal && !modal.classList.contains("is-hidden")) {
      closeHUDForceModal();
      return;
    }
    dismissHUD();
  }
});

window.addEventListener("pagehide", function () {
  closeHUDEventStream();
  clearHUDPollTimer();
  if (isDismissed || isSuperseded || !token || !navigator.sendBeacon) {
    return;
  }
  isDismissed = true;
  var url = "/api/hud/dismiss?beacon=1&token=" + encodeURIComponent(token);
  if (hudMarkdownHash) {
    url += "&hash=" + encodeURIComponent(hudMarkdownHash);
  }
  if (hudGeneration > 0) {
    url += "&gen=" + encodeURIComponent(String(hudGeneration));
  }
  navigator.sendBeacon(url);
});

window.addEventListener("DOMContentLoaded", function () {
  resetAutoDismissTimer();
  loadHUDState();
  hudPollTimer = setInterval(function () {
    loadHUDState();
  }, HUD_POLL_MS);
});

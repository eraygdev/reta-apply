(function (global) {
  function escapeHtml(str) {
    var s = str === null || str === undefined ? "" : String(str);
    return s
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;")
      .replace(/'/g, "&#39;");
  }

  function getSessionToken() {
    return new URLSearchParams(window.location.search).get("token");
  }

  function fetchJSON(token, url, opts) {
    opts = opts || {};
    opts.headers = opts.headers || {};
    opts.headers["X-Reta-Token"] = token;
    var sep = url.indexOf("?") >= 0 ? "&" : "?";
    return fetch(url + sep + "token=" + encodeURIComponent(token), opts).then(
      function (res) {
        if (!res.ok) {
          return res.text().then(function (txt) {
            var msg = txt || "HTTP " + res.status;
            try {
              var parsed = JSON.parse(txt);
              if (parsed && parsed.error) {
                msg = parsed.error;
              }
            } catch (e) {}
            throw new Error(msg);
          });
        }
        return res.json();
      },
    );
  }

  function collectTierApplyPlan(operations, appliedMap, activeTiers, selectedCand) {
    var targets = {};
    var redOps = [];
    var nonRedCount = 0;
    var blockedRedCount = 0;

    (operations || []).forEach(function (op) {
      if (appliedMap[op.id]) return;
      if (op.tier === "red" && (op.blocked || !op.can_apply)) {
        if (activeTiers.red) {
          blockedRedCount++;
        }
        return;
      }
      if (!op.blocked && op.can_apply && activeTiers[op.tier]) {
        targets[op.id] = selectedCand ? selectedCand[op.id] || 0 : 0;
        if (op.tier === "red") {
          redOps.push(op);
        } else {
          nonRedCount++;
        }
      }
    });

    return {
      targets: targets,
      redOps: redOps,
      nonRedCount: nonRedCount,
      blockedRedCount: blockedRedCount,
    };
  }

  function buildForceModalHTML(redOps, nonRedCount, blockedRedCount, leadText) {
    var itemsHtml = redOps
      .map(function (op) {
        return (
          "<li>" +
          escapeHtml(op.file_path || "(unknown)") +
          " (" +
          op.score +
          "% — " +
          escapeHtml(op.reason || "Low similarity") +
          ")</li>"
        );
      })
      .join("");

    var extraHtml = "";
    if (nonRedCount > 0) {
      extraHtml +=
        '<p class="modal-note">' +
        nonRedCount +
        " Exact/Near match(es) will also be applied together.</p>";
    }
    if (blockedRedCount > 0) {
      extraHtml +=
        '<p class="modal-note">' +
        blockedRedCount +
        " blocked/unmatched Red item(s) have no target location and will be skipped.</p>";
    }

    return (
      "<p>" +
      leadText +
      " <strong>" +
      redOps.length +
      "</strong> low-confidence Red match(es):</p>" +
      '<ul class="modal-list">' +
      itemsHtml +
      "</ul>" +
      extraHtml
    );
  }

  function syncTierButton(btnId, isChecked, countId, count) {
    var btn = document.getElementById(btnId);
    if (btn) {
      btn.classList.toggle("checked", isChecked);
      btn.setAttribute("aria-pressed", isChecked ? "true" : "false");
      var mark = btn.querySelector(".tier-check-mark");
      if (mark) {
        mark.textContent = isChecked ? "✓" : "";
      }
    }
    if (countId) {
      var countEl = document.getElementById(countId);
      if (countEl) {
        countEl.textContent = String(count);
      }
    }
  }

  function applyHistoryDelta(appliedMap, ids, isUndo, checkedMap) {
    var list = ids || [];
    if (isUndo) {
      if (list.length === 0) {
        return {};
      }
      list.forEach(function (id) {
        delete appliedMap[id];
      });
      return appliedMap;
    }
    list.forEach(function (id) {
      appliedMap[id] = true;
      if (checkedMap) {
        delete checkedMap[id];
      }
    });
    return appliedMap;
  }

  function createForceModalController(cfg) {
    var pendingTargets = null;
    return {
      open: function (targets, redOps, nonRedCount, blockedRedCount, leadText) {
        pendingTargets = targets;
        var total = Object.keys(targets).length;
        var bodyEl = document.getElementById(cfg.bodyId);
        var confirmBtn = document.getElementById(cfg.confirmBtnId);
        var modal = document.getElementById(cfg.modalId);
        if (bodyEl) {
          bodyEl.innerHTML = buildForceModalHTML(
            redOps,
            nonRedCount,
            blockedRedCount,
            leadText,
          );
        }
        if (confirmBtn) {
          confirmBtn.textContent = "Force Apply (" + total + ")";
        }
        if (modal) {
          modal.classList.remove("is-hidden");
        }
      },
      close: function () {
        pendingTargets = null;
        var modal = document.getElementById(cfg.modalId);
        if (modal) {
          modal.classList.add("is-hidden");
        }
      },
      onBackdrop: function (event) {
        if (event.target && event.target.id === cfg.modalId) {
          this.close();
        }
      },
      consumeTargets: function () {
        var targets = pendingTargets;
        this.close();
        return targets;
      },
    };
  }

  function runTierApplyPlan(opts) {
    var plan = collectTierApplyPlan(
      opts.operations,
      opts.appliedMap,
      opts.activeTiers,
      opts.selectedCand || null,
    );
    if (Object.keys(plan.targets).length === 0) {
      if (opts.activeTiers.red && plan.blockedRedCount > 0) {
        opts.onWarn(
          opts.blockedMsg ||
            "Blocked Red items cannot be applied automatically.",
        );
      } else {
        opts.onWarn(
          opts.emptyMsg || "No ready operations in the selected tiers.",
        );
      }
      return;
    }
    if (opts.activeTiers.red && plan.redOps.length > 0) {
      opts.onForce(plan);
      return;
    }
    opts.onExecute(plan.targets);
  }

  function submitApply(opts) {
    return fetchJSON(opts.token, "/api/apply", {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ selected: opts.selected, scope: opts.scope }),
    }).then(function (response) {
      var nextApplied = applyHistoryDelta(
        opts.appliedMap,
        response.applied_ids,
        false,
        opts.checkedMap || null,
      );
      var toast = response.warning
        ? {
            variant: "warn",
            message:
              "Applied " +
              response.applied_count +
              " change(s) with warning: " +
              response.warning,
          }
        : {
            variant: "ok",
            message: "Applied " + response.applied_count + " change(s).",
          };
      return {
        response: response,
        appliedMap: nextApplied,
        toast: toast,
      };
    });
  }

  function submitHistoryStep(opts) {
    var isUndo = opts.action === "undo";
    var endpoint = isUndo ? "/api/undo" : "/api/redo";
    return fetchJSON(opts.token, endpoint, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify({ scope: opts.scope }),
    }).then(function (response) {
      var deltaIds = isUndo ? response.undone_ids : response.redone_ids;
      var nextApplied = applyHistoryDelta(
        opts.appliedMap,
        deltaIds,
        isUndo,
        isUndo ? null : opts.checkedMap || null,
      );
      var message = isUndo
        ? "Restored " + response.restored_count + " file(s)."
        : "Re-applied " + response.reapplied_count + " file(s).";
      return {
        response: response,
        appliedMap: nextApplied,
        toast: { variant: "ok", message: message },
      };
    });
  }

  function showToastElement(elId, msg, cls) {
    var el = document.getElementById(elId);
    if (!el) return;
    el.textContent = msg;
    el.className = cls;
  }

  global.RetaApplyCommon = {
    getSessionToken: getSessionToken,
    escapeHtml: escapeHtml,
    fetchJSON: fetchJSON,
    collectTierApplyPlan: collectTierApplyPlan,
    runTierApplyPlan: runTierApplyPlan,
    submitApply: submitApply,
    submitHistoryStep: submitHistoryStep,
    buildForceModalHTML: buildForceModalHTML,
    syncTierButton: syncTierButton,
    applyHistoryDelta: applyHistoryDelta,
    createForceModalController: createForceModalController,
    showToastElement: showToastElement,
  };
})(window);
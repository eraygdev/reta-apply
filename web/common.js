(function (global) {
  function escapeHtml(str) {
    return (str || "")
      .replace(/&/g, "&amp;")
      .replace(/</g, "&lt;")
      .replace(/>/g, "&gt;")
      .replace(/"/g, "&quot;");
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
            throw new Error(txt || "HTTP " + res.status);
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

  function showToastElement(elId, msg, cls) {
    var el = document.getElementById(elId);
    if (!el) return;
    el.textContent = msg;
    el.className = cls;
  }

  global.RetaApplyCommon = {
    escapeHtml: escapeHtml,
    fetchJSON: fetchJSON,
    collectTierApplyPlan: collectTierApplyPlan,
    buildForceModalHTML: buildForceModalHTML,
    syncTierButton: syncTierButton,
    showToastElement: showToastElement,
  };
})(window);
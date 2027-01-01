(function () {
  "use strict";

  function refreshToggles() {
    var toggles = document.querySelectorAll("[data-toggle-target]");
    for (var i = 0; i < toggles.length; i++) {
      var toggle = toggles[i];
      var target = document.getElementById(toggle.getAttribute("data-toggle-target"));
      if (!target) {
        continue;
      }
      target.disabled = !toggle.checked;
    }
  }

  function toastRegion() {
    return document.querySelector("[data-toast-region]");
  }

  function dismissToast(toast) {
    if (!toast || toast.classList.contains("is-leaving")) {
      return;
    }
    toast.classList.add("is-leaving");
    window.setTimeout(function () {
      if (toast.parentNode) {
        toast.parentNode.removeChild(toast);
      }
    }, 160);
  }

  function scheduleToast(toast, timeout) {
    if (!isFinite(timeout) || timeout <= 0) {
      return;
    }
    window.setTimeout(function () {
      dismissToast(toast);
    }, timeout);
  }

  function showToast(message, kind, timeout) {
    var region = toastRegion();
    if (!region || !message) {
      return;
    }
    var error = kind === "error";
    var toast = document.createElement("div");
    toast.className = "toast " + (error ? "toast-error" : "toast-success");
    toast.setAttribute("role", error ? "alert" : "status");
    toast.setAttribute("data-toast", "");
    var text = document.createElement("span");
    text.className = "toast-message";
    text.textContent = message;
    var close = document.createElement("button");
    close.className = "toast-close";
    close.type = "button";
    close.setAttribute("data-toast-close", "");
    close.setAttribute("aria-label", region.getAttribute("data-close-label") || "Dismiss");
    close.textContent = "\u00d7";
    toast.appendChild(text);
    toast.appendChild(close);
    region.appendChild(toast);
    scheduleToast(toast, typeof timeout === "number" ? timeout : (error ? 0 : 5000));
  }

  function initToasts() {
    var region = toastRegion();
    if (!region) {
      return;
    }
    var toasts = region.querySelectorAll("[data-toast]");
    for (var i = 0; i < toasts.length; i++) {
      scheduleToast(toasts[i], parseInt(toasts[i].getAttribute("data-timeout"), 10));
    }
    try {
      var currentURL = new URL(window.location.href);
      if (currentURL.searchParams.has("notice")) {
        currentURL.searchParams.delete("notice");
        window.history.replaceState(null, "", currentURL.pathname + currentURL.search + currentURL.hash);
      }
    } catch (_) {
    }
    region.addEventListener("click", function (event) {
      var button = event.target.closest("[data-toast-close]");
      if (button) {
        dismissToast(button.closest("[data-toast]"));
      }
    });
  }

  function initDialogs() {
    var openers = document.querySelectorAll("[data-dialog-open]");
    for (var i = 0; i < openers.length; i++) {
      openers[i].addEventListener("click", function () {
        var dialog = document.getElementById(this.getAttribute("data-dialog-open"));
        if (dialog && typeof dialog.showModal === "function") {
          dialog.showModal();
        }
      });
    }
    var closers = document.querySelectorAll("[data-dialog-close]");
    for (var j = 0; j < closers.length; j++) {
      closers[j].addEventListener("click", function () {
        var dialog = this.closest("dialog");
        if (dialog) {
          dialog.close();
        }
      });
    }
    var dialogs = document.querySelectorAll("dialog");
    for (var k = 0; k < dialogs.length; k++) {
      dialogs[k].addEventListener("click", function (event) {
        if (event.target === this) {
          this.close();
        }
      });
    }
    var autoOpen = document.querySelector("dialog[data-auto-open]");
    if (autoOpen && typeof autoOpen.showModal === "function") {
      autoOpen.removeAttribute("data-auto-open");
      autoOpen.showModal();
    }
  }

  function fallbackCopy(value) {
    var textarea = document.createElement("textarea");
    textarea.value = value;
    textarea.setAttribute("readonly", "");
    textarea.style.position = "fixed";
    textarea.style.top = "-1000px";
    document.body.appendChild(textarea);
    textarea.select();
    var copied = false;
    try {
      copied = document.execCommand("copy");
    } catch (_) {
      copied = false;
    }
    document.body.removeChild(textarea);
    return copied;
  }

  function copyText(value) {
    if (navigator.clipboard && window.isSecureContext) {
      return navigator.clipboard.writeText(value).then(function () {
        return true;
      }, function () {
        return fallbackCopy(value);
      });
    }
    return Promise.resolve(fallbackCopy(value));
  }

  function initCopyFields() {
    var region = toastRegion();
    var successLabel = region ? region.getAttribute("data-copy-success") : "";
    var failedLabel = region ? region.getAttribute("data-copy-failed") : "";
    var triggers = document.querySelectorAll("[data-copy-value]");
    for (var i = 0; i < triggers.length; i++) {
      triggers[i].addEventListener("click", function () {
        var value = this.getAttribute("data-copy-value");
        if (!value) {
          return;
        }
        copyText(value).then(function (copied) {
          showToast(copied ? successLabel : failedLabel, copied ? "success" : "error", copied ? 3500 : 5000);
        });
      });
    }
  }

  function initDetailDialog(config) {
    var dialog = document.querySelector(config.dialogSelector);
    if (!dialog || typeof dialog.showModal !== "function") {
      return;
    }
    var fields = {};
    var nodes = dialog.querySelectorAll(config.fieldSelector);
    for (var i = 0; i < nodes.length; i++) {
      fields[nodes[i].getAttribute(config.fieldAttribute)] = nodes[i];
    }
    var triggers = document.querySelectorAll(config.triggerSelector);
    for (var j = 0; j < triggers.length; j++) {
      triggers[j].addEventListener("click", function () {
        var values = config.values(this);
        for (var key in values) {
          if (Object.prototype.hasOwnProperty.call(fields, key)) {
            fields[key].textContent = values[key] || "\u2014";
          }
        }
        dialog.showModal();
      });
    }
  }

  function initEventDialog() {
    initDetailDialog({
      dialogSelector: "[data-event-dialog]",
      fieldSelector: "[data-event-field]",
      fieldAttribute: "data-event-field",
      triggerSelector: "[data-event-detail]",
      values: function (trigger) {
        return {
          monitor: trigger.getAttribute("data-event-monitor"),
          type: trigger.getAttribute("data-event-type"),
          started: trigger.getAttribute("data-event-started"),
          ended: trigger.getAttribute("data-event-ended"),
          duration: trigger.getAttribute("data-event-duration"),
          message: trigger.getAttribute("data-event-message")
        };
      }
    });
  }

  function initNotificationContentDialog() {
    initDetailDialog({
      dialogSelector: "[data-notification-content-dialog]",
      fieldSelector: "[data-notification-content-field]",
      fieldAttribute: "data-notification-content-field",
      triggerSelector: "[data-notification-content]",
      values: function (trigger) {
        var meta = [trigger.getAttribute("data-time"), trigger.getAttribute("data-status")]
          .filter(function (value) { return value; })
          .join(" \u00b7 ");
        return {
          channel: trigger.getAttribute("data-channel"),
          meta: meta,
          payload: trigger.getAttribute("data-payload")
        };
      }
    });
  }

  function initHistoryTabs() {
    var tablist = document.querySelector("[data-history-tabs]");
    if (!tablist) {
      return;
    }
    var card = tablist.closest("[data-history-card]");
    if (!card) {
      return;
    }
    var tabs = Array.prototype.slice.call(tablist.querySelectorAll("[data-history-tab]"));
    var panels = card.querySelectorAll("[data-history-panel]");
    if (tabs.length === 0) {
      return;
    }

    function activate(id, focus) {
      tablist.hidden = false;
      for (var i = 0; i < tabs.length; i++) {
        var tab = tabs[i];
        var selected = tab.getAttribute("data-history-tab") === id;
        tab.classList.toggle("is-active", selected);
        tab.setAttribute("aria-selected", selected ? "true" : "false");
        tab.tabIndex = selected ? 0 : -1;
        if (selected && focus) {
          tab.focus();
        }
      }
      for (var j = 0; j < panels.length; j++) {
        panels[j].hidden = panels[j].id !== id;
        if (!panels[j].hidden) {
          var heatmap = panels[j].querySelector(".heatmap-scroll");
          if (heatmap) {
            heatmap.scrollLeft = heatmap.scrollWidth;
          }
        }
      }
    }

    for (var i = 0; i < tabs.length; i++) {
      tabs[i].addEventListener("click", function () {
        activate(this.getAttribute("data-history-tab"), false);
      });
      tabs[i].addEventListener("keydown", function (event) {
        var index = tabs.indexOf(this);
        var next = index;
        if (event.key === "ArrowRight") {
          next = (index + 1) % tabs.length;
        } else if (event.key === "ArrowLeft") {
          next = (index - 1 + tabs.length) % tabs.length;
        } else if (event.key === "Home") {
          next = 0;
        } else if (event.key === "End") {
          next = tabs.length - 1;
        } else {
          return;
        }
        event.preventDefault();
        activate(tabs[next].getAttribute("data-history-tab"), true);
      });
    }

    activate(tabs[0].getAttribute("data-history-tab"), false);
  }

  function storageGet(key) {
    try {
      return window.sessionStorage.getItem(key) || "";
    } catch (_) {
      return "";
    }
  }

  function storageSet(key, value) {
    try {
      window.sessionStorage.setItem(key, value);
    } catch (_) {
    }
  }

  function formatShowing(template, visible, total) {
    if (!template) {
      return visible + " / " + total;
    }
    return template.replace("%d", visible).replace("%d", total);
  }

  function monitorSelector(target) {
    return target === "status" ? "[data-status-monitor]" : "[data-monitor-card]";
  }

  function collectMonitorStatuses(region, target) {
    var nodes = region.querySelectorAll(monitorSelector(target));
    var statuses = target === "status" ? [] : {};
    for (var i = 0; i < nodes.length; i++) {
      var status = nodes[i].getAttribute("data-status") || "";
      if (target === "status") {
        statuses.push(status);
        continue;
      }
      var id = nodes[i].getAttribute("data-monitor-id");
      if (id) {
        statuses[id] = status;
      }
    }
    return statuses;
  }

  function setFilterButtons(buttons, attribute, active) {
    for (var i = 0; i < buttons.length; i++) {
      var button = buttons[i];
      var selected = button.getAttribute(attribute) === active;
      button.classList.toggle("is-active", selected);
      button.setAttribute("aria-pressed", selected ? "true" : "false");
      button.disabled = false;
    }
  }

  function initFilterView(config) {
    var toolbar = document.querySelector(config.toolbarSelector);
    if (!toolbar) {
      return;
    }
    var items = Array.prototype.slice.call(document.querySelectorAll(config.itemSelector));
    var buttons = Array.prototype.slice.call(toolbar.querySelectorAll(config.buttonSelector));
    var search = toolbar.querySelector(config.searchSelector);
    var result = toolbar.querySelector(config.resultSelector);
    var empty = document.querySelector(config.emptySelector);
    var resultsRegion = config.resultsSelector ? document.querySelector(config.resultsSelector) : null;
    var clear = empty ? empty.querySelector("[data-clear-filters]") : null;
    if (items.length === 0) {
      if (config.hideWhenEmpty) {
        toolbar.hidden = true;
      }
      return;
    }
    if (config.hideWhenEmpty) {
      toolbar.hidden = false;
    }
    if (buttons.length === 0) {
      return;
    }
    var state = storageGet(config.storageKey + ".filter") || "all";
    var query = storageGet(config.storageKey + ".q") || "";

    function apply() {
      var visible = 0;
      for (var i = 0; i < items.length; i++) {
        var item = items[i];
        var haystack = (item.getAttribute("data-search") || "").toLowerCase();
        var match = config.matches(state, item) && (!query || haystack.indexOf(query) !== -1);
        item.hidden = !match;
        if (match) {
          visible++;
        }
      }
      setFilterButtons(buttons, config.buttonAttribute, state);
      if (result) {
        result.textContent = formatShowing(result.getAttribute("data-result-template"), visible, items.length);
        result.hidden = state === "all" && !query;
      }
      if (empty) {
        empty.hidden = visible !== 0;
      }
      if (resultsRegion) {
        resultsRegion.hidden = visible === 0;
      }
    }

    for (var i = 0; i < buttons.length; i++) {
      buttons[i].addEventListener("click", function () {
        state = this.getAttribute(config.buttonAttribute);
        storageSet(config.storageKey + ".filter", state);
        apply();
      });
    }
    if (search) {
      search.disabled = false;
      search.value = query;
      search.addEventListener("input", function () {
        query = this.value.trim().toLowerCase();
        storageSet(config.storageKey + ".q", query);
        apply();
      });
    }
    if (clear) {
      clear.addEventListener("click", function () {
        state = "all";
        query = "";
        storageSet(config.storageKey + ".filter", state);
        storageSet(config.storageKey + ".q", query);
        if (search) {
          search.value = "";
        }
        apply();
        if (search) {
          search.focus();
        }
      });
    }
    apply();
  }

  function initMonitorFilters() {
    initFilterView({
      toolbarSelector: "[data-dashboard-toolbar]",
      itemSelector: "[data-monitor-card]",
      buttonSelector: "[data-monitor-filter]",
      buttonAttribute: "data-monitor-filter",
      searchSelector: "[data-monitor-search]",
      resultSelector: "[data-monitor-result]",
      resultsSelector: ".monitor-list-head",
      emptySelector: "[data-monitor-empty]",
      storageKey: "windwatch.dashboard",
      hideWhenEmpty: true,
      matches: function (state, card) {
        return state === "all" || card.getAttribute("data-status") === state;
      }
    });
  }

  function initEventFilters() {
    initFilterView({
      toolbarSelector: "[data-events-toolbar]",
      itemSelector: "[data-event-row]",
      buttonSelector: "[data-event-filter]",
      buttonAttribute: "data-event-filter",
      searchSelector: "[data-event-search]",
      resultSelector: "[data-events-result]",
      resultsSelector: "[data-events-results]",
      emptySelector: "[data-events-empty]",
      storageKey: "windwatch.events",
      matches: function (state, row) {
        var type = row.getAttribute("data-event-type") || "";
        var ongoing = row.getAttribute("data-event-ongoing") === "true";
        return state === "all" ||
          (state === "down" && type === "status-down") ||
          (state === "up" && type === "status-up") ||
          (state === "ongoing" && ongoing);
      }
    });
  }

  function initAutoRefresh() {
    var seconds = parseInt(document.body.getAttribute("data-auto-refresh") || "", 10);
    if (!(seconds > 0)) {
      return;
    }
    var meta = document.querySelector('meta[http-equiv="refresh"]');
    if (meta && meta.parentNode) {
      meta.parentNode.removeChild(meta);
    }
    var target = document.body.getAttribute("data-refresh-target") || "";
    var label = null;
    var template = "";
    var justNow = "";
    var failedText = "";
    var failed = false;
    var startedAt = Date.now();
    var lastAttempt = startedAt;
    var refreshing = false;
    var reloaded = false;
    var announcer = document.createElement("span");
    announcer.className = "visually-hidden";
    announcer.setAttribute("role", "status");
    announcer.setAttribute("aria-live", "polite");
    document.body.appendChild(announcer);

    function refreshLabelRefs() {
      label = document.querySelector("[data-refresh-label]");
      template = label ? label.getAttribute("data-refresh-template") || "" : "";
      justNow = label ? label.getAttribute("data-just-now") || "" : "";
      failedText = label ? label.getAttribute("data-refresh-failed") || "" : "";
    }

    function updateLabel() {
      if (failed || !label || !template) {
        return;
      }
      var elapsed = Math.max(0, Math.floor((Date.now() - startedAt) / 1000));
      label.textContent = elapsed < 5 && justNow ? justNow : template.replace("%d", elapsed);
    }

    function markRefreshFailed() {
      if (failed || reloaded) {
        return;
      }
      failed = true;
      if (label && failedText) {
        label.textContent = failedText;
        label.classList.add("is-stale");
      }
      announcer.textContent = failedText;
    }

    function clearRefreshFailed() {
      failed = false;
      announcer.textContent = "";
    }

    function liveRegion() {
      if (!target) {
        return null;
      }
      return document.querySelector('[data-live-region="' + target + '"]');
    }

    var usePartial = !!(target && liveRegion() && window.fetch && window.DOMParser);
    if (target === "dashboard" && !document.querySelector("[data-dashboard-toolbar]")) {
      usePartial = false;
    }

    function reloadPage() {
      if (reloaded) {
        return;
      }
      reloaded = true;
      window.location.reload();
    }

    function captureFocus() {
      var active = document.activeElement;
      var region = liveRegion();
      if (!active || !region || !region.contains(active)) {
        return null;
      }
      if (active.matches && active.matches("[data-monitor-search]")) {
        return { type: "search", start: active.selectionStart, end: active.selectionEnd };
      }
      var filter = active.closest ? active.closest("[data-monitor-filter]") : null;
      if (filter) {
        return { type: "filter", value: filter.getAttribute("data-monitor-filter") };
      }
      var row = active.closest ? active.closest("[data-monitor-id]") : null;
      if (row && active === row) {
        return { type: "row", id: row.getAttribute("data-monitor-id") };
      }
      return null;
    }

    function restoreFocus(state) {
      if (!state) {
        return;
      }
      if (state.type === "search") {
        var input = document.querySelector("[data-monitor-search]");
        if (input) {
          input.focus();
          if (input.setSelectionRange && state.start !== null && state.start !== undefined) {
            input.setSelectionRange(state.start, state.end);
          }
        }
        return;
      }
      if (state.type === "filter") {
        var selector = '[data-monitor-filter="' + state.value + '"]';
        var button = document.querySelector(selector);
        if (button) {
          button.focus();
        }
        return;
      }
      if (state.type === "row") {
        var rows = document.querySelectorAll("[data-monitor-id]");
        for (var i = 0; i < rows.length; i++) {
          if (rows[i].getAttribute("data-monitor-id") === state.id) {
            rows[i].focus({ preventScroll: true });
            return;
          }
        }
        var region = liveRegion();
        if (region) {
          region.setAttribute("tabindex", "-1");
          region.focus({ preventScroll: true });
        }
      }
    }

    function markStatusChanged(card) {
      card.classList.add("is-status-changed");
      window.setTimeout(function () {
        card.classList.remove("is-status-changed");
      }, 1000);
    }

    function flashChangedStatuses(previous) {
      var region = liveRegion();
      if (!region) {
        return;
      }
      var nodes = region.querySelectorAll(monitorSelector(target));
      if (target === "status" && previous.length !== nodes.length) {
        return;
      }
      for (var i = 0; i < nodes.length; i++) {
        var node = nodes[i];
        var status = node.getAttribute("data-status") || "";
        if (target === "status") {
          if (previous[i] && previous[i] !== status) {
            markStatusChanged(node);
          }
          continue;
        }
        var id = node.getAttribute("data-monitor-id");
        if (id && previous[id] && previous[id] !== status) {
          markStatusChanged(node);
        }
      }
    }

    function replaceFragment(html) {
      var active = document.activeElement;
      if (active && active.matches && active.matches("[data-monitor-search]")) {
        return;
      }
      var parsed = new DOMParser().parseFromString(html, "text/html");
      var next = parsed.querySelector('[data-live-region="' + target + '"]');
      var current = liveRegion();
      if (!next || !current || parsed.querySelector(".app-shell, .auth-header")) {
        reloadPage();
        return;
      }
      var focus = captureFocus();
      var previousStatuses = collectMonitorStatuses(current, target);
      current.innerHTML = next.innerHTML;
      refreshLabelRefs();
      clearRefreshFailed();
      if (target === "dashboard") {
        initMonitorFilters();
      }
      restoreFocus(focus);
      flashChangedStatuses(previousStatuses);
      startedAt = Date.now();
      updateLabel();
    }

    function fetchFragment() {
      if (refreshing || reloaded) {
        return;
      }
      refreshing = true;
      lastAttempt = Date.now();
      var options = {
        cache: "no-store",
        credentials: "same-origin",
        headers: {}
      };
      options.headers["X-WindWatch-Partial"] = target;
      var controller = typeof AbortController === "function" ? new AbortController() : null;
      if (controller) {
        options.signal = controller.signal;
        window.setTimeout(function () {
          controller.abort();
        }, 10000);
      }
      window.fetch(window.location.href, options).then(function (response) {
        if (response.status === 401 || response.status === 404) {
          reloadPage();
          return null;
        }
        if (!response.ok) {
          return null;
        }
        return response.text();
      }).then(function (html) {
        if (html === null) {
          markRefreshFailed();
          return;
        }
        replaceFragment(html);
      }).catch(function () {
        markRefreshFailed();
      }).then(function () {
        refreshing = false;
      });
    }

    function tick() {
      updateLabel();
      if (document.visibilityState === "hidden" || reloaded) {
        return;
      }
      if (usePartial) {
        var active = document.activeElement;
        if (active && active.matches && active.matches("[data-monitor-search]")) {
          return;
        }
        if (!refreshing && Date.now() - lastAttempt >= seconds * 1000) {
          fetchFragment();
        }
        return;
      }
      if (Date.now() - startedAt >= seconds * 1000) {
        reloadPage();
      }
    }

    refreshLabelRefs();
    updateLabel();
    window.setInterval(tick, 1000);
    document.addEventListener("visibilitychange", tick);
  }

  function initChannelTypeFields() {
    var selects = document.querySelectorAll("[data-channel-type-select]");
    for (var i = 0; i < selects.length; i++) {
      (function (select) {
        var form = select.closest("form");
        if (!form) {
          return;
        }
        var groups = form.querySelectorAll("[data-channel-fields]");
        var typeField = form.querySelector("[data-channel-type-field]");
        var formatField = form.querySelector("[data-webhook-format-field]");
        function refresh() {
          var active = select.value;
          var webhook = active === "webhook";
          for (var j = 0; j < groups.length; j++) {
            var group = groups[j];
            var match = group.getAttribute("data-channel-fields") === active;
            group.hidden = !match;
            var fields = group.querySelectorAll("input, select, textarea");
            for (var k = 0; k < fields.length; k++) {
              fields[k].disabled = !match;
            }
          }
          if (typeField) {
            typeField.classList.toggle("is-wide", !webhook);
          }
          if (formatField) {
            formatField.hidden = !webhook;
            var formatSelects = formatField.querySelectorAll("select");
            for (var m = 0; m < formatSelects.length; m++) {
              formatSelects[m].disabled = !webhook;
            }
          }
        }
        select.addEventListener("change", refresh);
        refresh();
      })(selects[i]);
    }
  }

  function initWebhookFormatFields() {
    var selects = document.querySelectorAll("[data-webhook-format-select]");
    for (var i = 0; i < selects.length; i++) {
      (function (select) {
        var form = select.closest("form");
        if (!form) {
          return;
        }
        var groups = form.querySelectorAll("[data-webhook-secret]");
        function refresh() {
          var hide = select.value === "wecom";
          for (var j = 0; j < groups.length; j++) {
            groups[j].hidden = hide;
          }
        }
        select.addEventListener("change", refresh);
        refresh();
      })(selects[i]);
    }
  }

  function initAutoSubmitForms() {
    var forms = document.querySelectorAll("form[data-auto-submit]");
    for (var i = 0; i < forms.length; i++) {
      forms[i].addEventListener("change", function () {
        if (typeof this.requestSubmit === "function") {
          this.requestSubmit();
        } else {
          this.submit();
        }
      });
    }
  }

  function initConfirmForms() {
    document.addEventListener("submit", function (event) {
      var form = event.target.closest("form[data-confirm]");
      if (!form) {
        return;
      }
      if (!window.confirm(form.getAttribute("data-confirm") || "")) {
        event.preventDefault();
      }
    });
  }

  function formSubmitButtons(form) {
    var candidates = document.querySelectorAll('button:not([type]), button[type="submit"], input[type="submit"]');
    var buttons = [];
    for (var i = 0; i < candidates.length; i++) {
      if (candidates[i].form === form) {
        buttons.push(candidates[i]);
      }
    }
    return buttons;
  }

  function clearPendingForm(form) {
    if (!form) {
      return;
    }
    form.classList.remove("is-pending");
    form.removeAttribute("aria-busy");
    form.removeAttribute("data-submitting");
    var buttons = formSubmitButtons(form);
    for (var i = 0; i < buttons.length; i++) {
      if (buttons[i].hasAttribute("data-pending-disabled")) {
        buttons[i].classList.remove("is-pending");
        buttons[i].disabled = false;
        buttons[i].removeAttribute("data-pending-disabled");
      }
    }
  }

  function resetAllPendingForms() {
    var forms = document.querySelectorAll("form[data-submitting], form[aria-busy='true']");
    for (var i = 0; i < forms.length; i++) {
      clearPendingForm(forms[i]);
    }
    var buttons = document.querySelectorAll("[data-pending-disabled]");
    for (var j = 0; j < buttons.length; j++) {
      buttons[j].classList.remove("is-pending");
      buttons[j].disabled = false;
      buttons[j].removeAttribute("data-pending-disabled");
    }
  }

  function initPendingForms() {
    document.addEventListener("submit", function (event) {
      if (event.defaultPrevented) {
        return;
      }
      var form = event.target;
      if (!form || form.tagName !== "FORM") {
        return;
      }
      if ((form.getAttribute("method") || "get").toLowerCase() !== "post") {
        return;
      }
      if ((form.getAttribute("action") || "") === "/logout") {
        return;
      }
      if (form.hasAttribute("data-submitting")) {
        event.preventDefault();
        return;
      }
      form.setAttribute("data-submitting", "");
      form.setAttribute("aria-busy", "true");
      var submitter = event.submitter;
      if (submitter && submitter.classList) {
        submitter.classList.add("is-pending");
      }
      var buttons = formSubmitButtons(form);
      for (var i = 0; i < buttons.length; i++) {
        if (!buttons[i].disabled) {
          buttons[i].disabled = true;
          buttons[i].setAttribute("data-pending-disabled", "");
        }
      }
      window.setTimeout(function () {
        if (event.defaultPrevented) {
          clearPendingForm(form);
          return;
        }
        if (!document.body.contains(form)) {
          return;
        }
        form.classList.add("is-pending");
      }, 120);
    });
    window.addEventListener("pageshow", resetAllPendingForms);
  }

  function initHTTPSChecks() {
    var urlInput = document.querySelector("input[name='url']");
    if (!urlInput) {
      return;
    }
    var cert = document.querySelector("input[name='cert_check']");
    if (!cert) {
      return;
    }
    function refresh() {
      var value = urlInput.value.trim();
      var plainHTTP = /^http:\/\//i.test(value);
      if (plainHTTP) {
        cert.checked = false;
      }
      cert.disabled = plainHTTP;
      refreshToggles();
    }
    urlInput.addEventListener("input", refresh);
    refresh();
  }

  function initPublicMonitorSelection() {
    var groups = document.querySelector("[data-public-monitor-groups]");
    if (!groups) {
      return;
    }
    var buttons = document.querySelectorAll("[data-public-select]");
    for (var i = 0; i < buttons.length; i++) {
      buttons[i].disabled = false;
      buttons[i].addEventListener("click", function () {
        var checked = this.getAttribute("data-public-select") === "all";
        var boxes = groups.querySelectorAll('input[name="public_monitors"]');
        for (var j = 0; j < boxes.length; j++) {
          boxes[j].checked = checked;
        }
      });
    }
  }

  function initTopbarScroll() {
    var topbar = document.querySelector(".topbar");
    if (!topbar) {
      return;
    }
    var mobileQuery = window.matchMedia("(max-width: 760px)");
    var lastY = window.pageYOffset || 0;
    var ticking = false;

    function sync() {
      var y = window.pageYOffset || document.documentElement.scrollTop || 0;
      if (!mobileQuery.matches) {
        topbar.classList.remove("is-condensed");
        lastY = y;
        return;
      }
      var delta = y - lastY;
      if (Math.abs(delta) < 4) {
        if (y <= 16) {
          topbar.classList.remove("is-condensed");
          lastY = y;
        }
        return;
      }
      var goingDown = delta > 0;
      lastY = y;
      if (y <= 16 || !goingDown) {
        topbar.classList.remove("is-condensed");
      } else if (y > 56) {
        topbar.classList.add("is-condensed");
      }
    }

    window.addEventListener("scroll", function () {
      if (ticking) {
        return;
      }
      ticking = true;
      window.requestAnimationFrame(function () {
        sync();
        ticking = false;
      });
    }, { passive: true });

    window.addEventListener("resize", function () {
      lastY = window.pageYOffset || 0;
      if (!mobileQuery.matches || lastY <= 16) {
        topbar.classList.remove("is-condensed");
      } else if (lastY > 56) {
        topbar.classList.add("is-condensed");
      }
    });

    sync();
  }

  function initChartTooltips() {
    var SVG_NS = "http://www.w3.org/2000/svg";
    var scope = ".long-range-chart, .latency-chart, .bars, .heatmap-table";
    var interactiveScope = ".long-range-chart, .latency-chart, .heatmap-table";
    var tip = document.createElement("div");
    tip.className = "chart-tooltip";
    tip.setAttribute("role", "tooltip");
    tip.hidden = true;
    document.body.appendChild(tip);
    var detail = document.createElement("div");
    detail.className = "visually-hidden";
    detail.setAttribute("role", "status");
    detail.setAttribute("aria-live", "polite");
    document.body.appendChild(detail);
    var active = null;
    var saved = null;
    var activeText = "";
    var pinned = false;
    var keyboardRoot = null;
    var keyboardIndex = -1;

    function source(el) {
      if (!el || el.nodeType !== 1 || !el.closest(scope)) {
        return null;
      }
      var group = el.closest("g.latency-hover");
      if (group) {
        return group;
      }
      if (el.namespaceURI === SVG_NS) {
        return el.matches("rect, circle, path") ? el : null;
      }
      return el.matches(".bars span, .heatmap-table td") ? el : null;
    }

    function textOf(node) {
      if (node.namespaceURI === SVG_NS) {
        var title = node.querySelector(":scope > title");
        return title ? title.textContent : "";
      }
      return node.getAttribute("title") || "";
    }

    function restore() {
      if (!active) {
        return;
      }
      if (saved !== null) {
        if (active.namespaceURI === SVG_NS) {
          active.appendChild(saved);
        } else {
          active.setAttribute("title", saved);
        }
      }
      active = null;
      saved = null;
    }

    function hide() {
      restore();
      tip.hidden = true;
      pinned = false;
      keyboardRoot = null;
      keyboardIndex = -1;
      detail.textContent = "";
    }

    function place(x, y) {
      var pad = 8;
      var width = tip.offsetWidth;
      var height = tip.offsetHeight;
      var left = x + 14;
      if (left + width > window.innerWidth - pad) {
        left = x - width - 14;
      }
      if (left < pad) {
        left = pad;
      }
      var top = y + 18;
      if (top + height > window.innerHeight - pad) {
        top = y - height - 12;
      }
      if (top < pad) {
        top = pad;
      }
      tip.style.left = left + "px";
      tip.style.top = top + "px";
    }

    function show(node, x, y) {
      var text = node === active ? activeText : textOf(node);
      if (!text) {
        hide();
        return false;
      }
      if (active !== node) {
        restore();
        active = node;
        activeText = text;
        if (node.namespaceURI === SVG_NS) {
          saved = node.querySelector(":scope > title");
          if (saved) {
            node.removeChild(saved);
          }
        } else {
          saved = node.getAttribute("title");
          node.removeAttribute("title");
        }
        tip.textContent = text;
        tip.hidden = false;
      }
      place(x, y);
      return true;
    }

    function announce(node) {
      var text = node === active ? activeText : textOf(node);
      if (text) {
        detail.textContent = text;
      }
    }

    function chartItems(root) {
      var nodes;
      if (root.matches(".latency-chart")) {
        nodes = root.querySelectorAll("g.latency-hover");
      } else if (root.matches(".long-range-chart")) {
        nodes = root.querySelectorAll("rect");
      } else {
        nodes = root.querySelectorAll("td");
      }
      var items = [];
      for (var i = 0; i < nodes.length; i++) {
        if (textOf(nodes[i])) {
          items.push(nodes[i]);
        }
      }
      return items;
    }

    function showChartItem(root, index) {
      var items = chartItems(root);
      if (!items.length) {
        return;
      }
      if (index < 0) {
        index = 0;
      }
      if (index >= items.length) {
        index = items.length - 1;
      }
      keyboardRoot = root;
      keyboardIndex = index;
      pinned = false;
      var node = items[index];
      var rect = node.getBoundingClientRect();
      show(node, rect.left + rect.width / 2, rect.bottom);
      announce(node);
      if (node.scrollIntoView) {
        node.scrollIntoView({ block: "nearest", inline: "nearest" });
      }
    }

    document.addEventListener("pointerover", function (event) {
      if (event.pointerType === "touch") {
        hide();
        return;
      }
      var node = source(event.target);
      if (!node) {
        if (!pinned) {
          hide();
        }
        return;
      }
      show(node, event.clientX, event.clientY);
    });

    document.addEventListener("pointermove", function (event) {
      if (event.pointerType === "touch" || !active || pinned) {
        return;
      }
      var node = source(event.target);
      if (node !== active) {
        if (node) {
          show(node, event.clientX, event.clientY);
        } else {
          hide();
        }
        return;
      }
      place(event.clientX, event.clientY);
    }, { passive: true });

    document.addEventListener("pointerout", function (event) {
      if (!event.relatedTarget && !pinned && !keyboardRoot) {
        hide();
      }
    });

    document.addEventListener("pointerdown", function (event) {
      if (pinned && !source(event.target)) {
        hide();
      }
    }, true);

    document.addEventListener("click", function (event) {
      var node = source(event.target);
      if (!node || !node.closest(interactiveScope)) {
        if (pinned) {
          hide();
        }
        return;
      }
      var text = node === active ? activeText : textOf(node);
      if (!text) {
        return;
      }
      event.preventDefault();
      if (pinned && active === node) {
        hide();
        return;
      }
      var rect = node.getBoundingClientRect();
      var x = event.clientX || rect.left + rect.width / 2;
      var y = event.clientY || rect.bottom;
      pinned = true;
      keyboardRoot = null;
      keyboardIndex = -1;
      show(node, x, y);
      announce(node);
    });

    document.addEventListener("keydown", function (event) {
      var root = event.target && event.target.closest ? event.target.closest(interactiveScope) : null;
      if (!root) {
        if (event.key === "Escape" && active) {
          hide();
        }
        return;
      }
      if (event.key === "Escape") {
        hide();
        return;
      }
      var key = event.key;
      if (key !== "ArrowRight" && key !== "ArrowDown" && key !== "ArrowLeft" &&
          key !== "ArrowUp" && key !== "Home" && key !== "End" && key !== "Enter" && key !== " ") {
        return;
      }
      restore();
      var items = chartItems(root);
      if (!items.length) {
        return;
      }
      var current = keyboardRoot === root ? keyboardIndex : -1;
      var next = current;
      if (key === "ArrowRight" || key === "ArrowDown") {
        next = current < 0 ? 0 : Math.min(current + 1, items.length - 1);
      } else if (key === "ArrowLeft" || key === "ArrowUp") {
        next = current < 0 ? items.length - 1 : Math.max(current - 1, 0);
      } else if (key === "Home") {
        next = 0;
      } else if (key === "End") {
        next = items.length - 1;
      } else if (current < 0) {
        next = 0;
      }
      event.preventDefault();
      showChartItem(root, next);
    });

    document.addEventListener("focusout", function (event) {
      if (!keyboardRoot) {
        return;
      }
      var related = event.relatedTarget;
      if (!related || !keyboardRoot.contains(related)) {
        hide();
      }
    });

    window.addEventListener("scroll", hide, { passive: true, capture: true });
    window.addEventListener("resize", hide);
    window.addEventListener("blur", hide);
  }

  document.addEventListener("DOMContentLoaded", function () {
    refreshToggles();
    var toggles = document.querySelectorAll("[data-toggle-target]");
    for (var i = 0; i < toggles.length; i++) {
      toggles[i].addEventListener("change", function () {
        refreshToggles();
      });
    }

    initTopbarScroll();
    initHistoryTabs();
    initMonitorFilters();
    initEventFilters();
    initPublicMonitorSelection();
    initAutoRefresh();
    initChannelTypeFields();
    initWebhookFormatFields();
    initHTTPSChecks();
    initToasts();
    initDialogs();
    initCopyFields();
    initAutoSubmitForms();
    initConfirmForms();
    initPendingForms();
    initEventDialog();
    initNotificationContentDialog();
    initChartTooltips();
  });
})();

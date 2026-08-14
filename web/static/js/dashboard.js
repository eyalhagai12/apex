(function () {
  var CHART_HEIGHT = 480;

  var INTERVAL_SECONDS = {
    "1Min": 60,
    "5Min": 300,
    "15Min": 900,
    "1H": 3600,
    "1D": 86400,
  };

  function bucketStart(unixSeconds, intervalSeconds) {
    return Math.floor(unixSeconds / intervalSeconds) * intervalSeconds;
  }

  // Live SSE ticks are always raw 1-minute bars. When a panel is displaying
  // a coarser interval, fold each tick into the currently forming bucket
  // (extend it) or roll over to a new one, so the chart keeps updating live
  // regardless of the selected interval.
  function applyLiveBar(panel, raw) {
    var intervalSeconds = INTERVAL_SECONDS[panel.dataset.timeframe] || 60;
    var time = bucketStart(raw.time, intervalSeconds);

    var last = panel._lastBar;
    var merged;
    if (last && last.time === time) {
      merged = {
        time: time,
        open: last.open,
        high: Math.max(last.high, raw.high),
        low: Math.min(last.low, raw.low),
        close: raw.close,
      };
    } else {
      merged = {
        time: time,
        open: raw.open,
        high: raw.high,
        low: raw.low,
        close: raw.close,
      };
    }
    panel._lastBar = merged;
    panel._series.update(merged);
    updateTicker(panel.dataset.symbol, merged.close, panel._dayOpen);
  }

  // Updates the live ticker strip cell for symbol, if one is present on the
  // page. Price direction (for the flash) compares against the cell's own
  // previously displayed price; the day-change badge compares against
  // dayOpen, the open of the first bar in whatever range is currently
  // loaded for that symbol's chart (see hydrate()).
  function updateTicker(symbol, price, dayOpen) {
    var priceEl = document.querySelector('[data-ticker-price="' + symbol + '"]');
    var chgEl = document.querySelector('[data-ticker-chg="' + symbol + '"]');
    var cellEl = document.querySelector('[data-ticker-symbol="' + symbol + '"]');
    if (!priceEl || !chgEl || !cellEl) {
      return;
    }

    var prevPrice = parseFloat(priceEl.dataset.value || "");
    priceEl.textContent = price.toFixed(2);
    priceEl.dataset.value = price;

    if (dayOpen) {
      var pct = ((price - dayOpen) / dayOpen) * 100;
      var up = pct >= 0;
      chgEl.textContent = (up ? "▲ " : "▼ ") + Math.abs(pct).toFixed(2) + "%";
      chgEl.classList.toggle("text-chart-up", up);
      chgEl.classList.toggle("text-chart-down", !up);
      chgEl.classList.toggle("text-text-muted", false);
    }

    if (!isNaN(prevPrice) && prevPrice !== price) {
      var tickUp = price > prevPrice;
      cellEl.classList.remove("animate-flash-up", "animate-flash-down");
      void cellEl.offsetWidth;
      cellEl.classList.add(tickUp ? "animate-flash-up" : "animate-flash-down");
    }
  }

  // Strategy status dot classes, keyed by domain.Status string values -
  // mirrors strategy/web/panel.templ's statusDot templ.
  var STRATEGY_STATUS_DOT_CLASSES = {
    active: "bg-primary animate-pulse",
    error: "bg-danger",
    pending: "border border-primary",
    inactive: "border border-text-muted",
  };

  // Patches a strategy row's status dot/text/tooltip in place from an SSE
  // "status" event payload ({id, status, lastError}), following the same
  // "look up by data-* attribute, mutate in place" convention as
  // updateTicker - no HTML swap involved.
  function updateStrategyStatus(payload) {
    var wrap = document.querySelector('[data-strategy-status="' + payload.id + '"]');
    if (!wrap) {
      return;
    }
    var dot = wrap.querySelector(".strategy-status-dot");
    var text = wrap.querySelector(".strategy-status-text");
    if (dot) {
      dot.className =
        "strategy-status-dot inline-block w-1.5 h-1.5 rounded-full " +
        (STRATEGY_STATUS_DOT_CLASSES[payload.status] || STRATEGY_STATUS_DOT_CLASSES.inactive);
    }
    if (text) {
      text.textContent = payload.status;
    }
    wrap.title = payload.lastError || "";
  }

  // Opens a single page-level EventSource for strategy status changes (not
  // one per row - unlike chart panels, which each subscribe to a different
  // market-data stream, the strategies list is one shared resource).
  function connectStrategyEvents() {
    var es = new EventSource("/web/strategies/events");
    es.addEventListener("status", function (evt) {
      try {
        updateStrategyStatus(JSON.parse(evt.data));
      } catch (e) {}
    });
  }

  function themeColor(name, fallback) {
    var v = getComputedStyle(document.documentElement)
      .getPropertyValue(name)
      .trim();
    return v || fallback;
  }

  function showSpinner(panel) {
    var container = panel.querySelector(".chart-container");
    if (!container || container.querySelector(".spinner-overlay")) {
      return;
    }
    var overlay = document.createElement("div");
    overlay.className =
      "spinner-overlay absolute inset-0 flex items-center justify-center bg-surface z-10";
    var spinner = document.createElement("div");
    spinner.className =
      "w-8 h-8 rounded-full border-[3px] border-border border-t-primary animate-spin";
    overlay.appendChild(spinner);
    container.appendChild(overlay);
  }

  function hideSpinner(panel) {
    var container = panel.querySelector(".chart-container");
    var overlay = container && container.querySelector(".spinner-overlay");
    if (overlay) {
      overlay.remove();
    }
  }

  function hydrate(panel) {
    var symbol = panel.dataset.symbol;
    var tf = panel.dataset.timeframe;
    showSpinner(panel);
    return fetch(
      "/web/bars?symbol=" +
        encodeURIComponent(symbol) +
        "&timeframe=" +
        encodeURIComponent(tf),
    )
      .then(function (res) {
        return res.ok ? res.json() : [];
      })
      .then(function (bars) {
        panel._series.setData(bars);
        panel._chart.timeScale().fitContent();
        panel._lastBar = bars.length ? bars[bars.length - 1] : null;
        panel._dayOpen = bars.length ? bars[0].open : null;
        if (panel._lastBar) {
          updateTicker(symbol, panel._lastBar.close, panel._dayOpen);
        }
      })
      .finally(function () {
        hideSpinner(panel);
      });
  }

  function closePanelResources(panel) {
    if (panel._eventSource) {
      panel._eventSource.close();
    }
    if (panel._resizeObserver) {
      panel._resizeObserver.disconnect();
    }
  }

  function teardownPanel(panel, message) {
    closePanelResources(panel);

    var alert = document.createElement("div");
    alert.className =
      "px-4 py-2 rounded-md text-sm border border-red-500 bg-red-50 text-red-700";
    alert.textContent =
      panel.dataset.symbol +
      " " +
      panel.dataset.timeframe +
      ": " +
      message +
      " ";

    var dismiss = document.createElement("button");
    dismiss.type = "button";
    dismiss.className =
      "inline-flex items-center justify-center gap-2 px-4 py-2 rounded-md text-sm font-medium bg-surface text-text border border-border hover:bg-bg-subtle transition-colors ml-2";
    dismiss.textContent = "Dismiss";
    dismiss.addEventListener("click", function () {
      panel.remove();
    });
    alert.appendChild(dismiss);

    var container = panel.querySelector(".chart-container");
    if (container) {
      container.replaceWith(alert);
    } else {
      panel.appendChild(alert);
    }
  }

  function connectEvents(panel) {
    showSpinner(panel);
    var symbol = panel.dataset.symbol;
    var es = new EventSource(
      "/web/events?symbol=" + encodeURIComponent(symbol),
    );
    es.addEventListener("bar", function (evt) {
      applyLiveBar(panel, JSON.parse(evt.data));
    });
    es.addEventListener("backfill_complete", function (evt) {
      var payload = {};
      try {
        payload = JSON.parse(evt.data);
      } catch (e) {
        payload = {};
      }
      if (payload.error) {
        teardownPanel(panel, payload.error);
        return;
      }
      hydrate(panel);
    });
    es.addEventListener("unsubscribed", function () {
      es.close();
    });
    panel._eventSource = es;
  }

  function initChart(panel) {
    var container = panel.querySelector(".chart-container");
    if (!container) {
      return;
    }

    var chart = LightweightCharts.createChart(container, {
      width: container.clientWidth,
      height: CHART_HEIGHT,
      layout: {
        background: { color: themeColor("--color-surface", "#111826") },
        textColor: themeColor("--color-text", "#e4e9f0"),
      },
      grid: {
        vertLines: { color: themeColor("--color-border", "#1f2a3b") },
        horzLines: { color: themeColor("--color-border", "#1f2a3b") },
      },
      timeScale: { timeVisible: true, secondsVisible: false },
    });

    var series = chart.addCandlestickSeries({
      upColor: themeColor("--color-chart-up", "#3ecf8e"),
      downColor: themeColor("--color-chart-down", "#ff5d5d"),
      borderVisible: false,
      wickUpColor: themeColor("--color-chart-up", "#3ecf8e"),
      wickDownColor: themeColor("--color-chart-down", "#ff5d5d"),
    });

    panel._chart = chart;
    panel._series = series;

    var resizeObserver = new ResizeObserver(function (entries) {
      entries.forEach(function (entry) {
        chart.applyOptions({ width: entry.contentRect.width });
      });
    });
    resizeObserver.observe(container);
    panel._resizeObserver = resizeObserver;

    var intervalSelect = panel.querySelector(".interval-select");
    if (intervalSelect) {
      intervalSelect.addEventListener("change", function () {
        panel.dataset.timeframe = intervalSelect.value;
        panel._lastBar = null;
        hydrate(panel);
      });
    }

    hydrate(panel).then(function () {
      connectEvents(panel);
    });
  }

  function findNewPanels(node) {
    if (!node) {
      return [];
    }
    if (node.matches && node.matches(".chart-panel[data-symbol]")) {
      return [node];
    }
    if (node.querySelectorAll) {
      return Array.prototype.slice.call(
        node.querySelectorAll(".chart-panel[data-symbol]"),
      );
    }
    return [];
  }

  document.body.addEventListener("htmx:load", function (evt) {
    findNewPanels(evt.detail.elt).forEach(function (panel) {
      if (panel._chartInitialized) {
        return;
      }
      panel._chartInitialized = true;
      initChart(panel);
    });
  });

  // Fires just before htmx swaps a chart panel out (e.g. the unsubscribe
  // button's outerHTML swap) - close its EventSource/ResizeObserver first so
  // removing the panel from the DOM doesn't leak an open SSE connection.
  document.body.addEventListener("htmx:beforeSwap", function (evt) {
    var target = evt.detail.target;
    if (target && target.classList && target.classList.contains("chart-panel")) {
      closePanelResources(target);
    }
  });

  document.addEventListener("DOMContentLoaded", function () {
    var form = document.getElementById("subscribe-form");
    if (!form) {
      return;
    }
    form.addEventListener("submit", function (evt) {
      var symbol = form.symbol.value.trim().toUpperCase();
      var existing = document.getElementById("chart-panel-" + symbol);
      if (existing) {
        evt.preventDefault();
        evt.stopPropagation();
        existing.scrollIntoView({ behavior: "smooth", block: "center" });
      }
    });
  });

  document.addEventListener("DOMContentLoaded", function () {
    if (document.getElementById("strategies-list")) {
      connectStrategyEvents();
    }
  });
})();

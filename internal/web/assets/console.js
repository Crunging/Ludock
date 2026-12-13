// Console page: an xterm view over one WebSocket for Docker logs, a game
// console, or an administrator shell. The server authorizes the socket and
// rechecks access before every frame; this script only displays output and
// sends commands the user typed. Commands are never resent automatically.
"use strict";
(function () {
  var root = document.querySelector("[data-console-terminal]");
  var wrapper = document.querySelector(".console-wrapper");
  if (!root || !wrapper || !window.Terminal) return;

  var socketPath = wrapper.getAttribute("data-console");
  var mode = wrapper.getAttribute("data-console-mode");
  var running = wrapper.hasAttribute("data-running");
  var statusBox = document.querySelector("[data-console-status]");
  var errorBox = document.querySelector("[data-console-error]");
  var retryButton = document.querySelector("[data-console-retry]");
  var pauseButton = document.querySelector("[data-console-pause]");
  var pausedNote = document.querySelector("[data-console-paused-note]");
  var form = document.querySelector("[data-console-form]");
  var input = document.getElementById("console-input");
  var sendButton = document.getElementById("btn-console-send");
  var limit = input && Number(input.dataset.maxCommand);
  var limitNotice = document.getElementById("console-limit");
  var feedback = document.querySelector("[data-console-feedback]");
  var quickButtons = document.querySelectorAll("[data-console-command]");

  var colors = getComputedStyle(document.documentElement);
  var css = function (name, fallback) { return colors.getPropertyValue(name).trim() || fallback; };
  var background = css("--terminal", "#061417");
  var fontFamily = css("--mono", "monospace");
  var terminal = new window.Terminal({
    theme: {
      background: background, foreground: css("--terminal-fg", "#dce8e6"), cursor: css("--accent", "#ff8b2b"),
      cursorAccent: background, selectionBackground: "rgba(255, 139, 43, 0.3)",
      black: background, red: "#ff8a7f", green: "#7fe08a", yellow: "#f5c83a", blue: "#8ca6ff", magenta: "#d0a2ff",
      cyan: "#7fd8e0", white: "#d3dedc", brightBlack: "#6f8a8a", brightRed: "#ffb0a8", brightGreen: "#a4ecac",
      brightYellow: "#fbe08a", brightBlue: "#b3c3ff", brightMagenta: "#e2c4ff", brightCyan: "#a8e8ee", brightWhite: "#f2f7f6",
    },
    // xterm measures glyph width once, so start on a font that is already present.
    fontFamily: "ui-monospace, monospace",
    fontSize: 14, lineHeight: 1.4, cursorBlink: true, cursorStyle: "bar", scrollback: 5000, convertEol: true, disableStdin: true,
  });
  var fitAddon = new window.FitAddon.FitAddon();
  terminal.loadAddon(fitAddon);
  // Nothing in output is a link: players write it, and an address that only
  // looks trusted is one click from a phishing page. OSC 8 hyperlinks keep
  // just their text.
  terminal.parser.registerOscHandler(8, function () { return true; });
  terminal.open(root);
  // Resizes refit the terminal at most once per frame.
  var fitQueued = false;
  var fit = function () {
    if (fitQueued) return;
    fitQueued = true;
    requestAnimationFrame(function () {
      fitQueued = false;
      try { fitAddon.fit(); } catch (error) { /* Hidden terminals cannot be measured. */ }
    });
  };
  fit();
  if (window.ResizeObserver) new ResizeObserver(fit).observe(root);
  window.addEventListener("resize", fit);
  if (document.fonts) {
    document.fonts.load("14px " + fontFamily).then(function () {
      terminal.options.fontFamily = fontFamily;
      fit();
    }, function () {});
  }

  // A burst of messages reaches the terminal as one write per frame.
  var pending = "", flushQueued = false;
  function flush() {
    flushQueued = false;
    if (pending) terminal.write(pending);
    pending = "";
  }
  function output(text) {
    pending += text;
    if (pending.length > 262144) flush();
    else if (!flushQueued) {
      flushQueued = true;
      // Hidden tabs skip animation frames; a timer still drains output.
      setTimeout(flush, 16);
    }
  }
  function write(message) {
    switch (message.type) {
      case "stdout": output(message.data); break;
      case "stderr": output("\x1b[31m" + message.data + "\x1b[0m"); break;
      case "system": output("\x1b[36m[system] " + message.data + "\x1b[0m\r\n"); break;
      case "error": output("\x1b[31;1m[error] " + message.data + "\x1b[0m\r\n"); break;
      default: output("\x1b[31;1m[error] Received an invalid console message\x1b[0m\r\n");
    }
  }

  // Pausing logs holds output in a bounded buffer.
  var paused = false, held = [], heldChars = 0, dropped = false;
  if (pauseButton) {
    pauseButton.addEventListener("click", function () {
      if (paused) {
        if (dropped) output("\x1b[33m[system] Some paused output was dropped to save memory\x1b[0m\r\n");
        held.splice(0).forEach(write);
        heldChars = 0;
        dropped = false;
      }
      paused = !paused;
      pauseButton.textContent = paused ? "Resume" : "Pause";
      pauseButton.setAttribute("aria-pressed", String(paused));
      pauseButton.classList.toggle("console-pause--active", paused);
      if (pausedNote) pausedNote.hidden = !paused;
    });
  }
  function receive(message) {
    if (mode === "logs" && paused) {
      held.push(message);
      heldChars += message.data.length;
      while (held.length > 500 || heldChars > 1000000) {
        heldChars -= held.shift().data.length;
        dropped = true;
      }
      return;
    }
    write(message);
  }

  // Wait for console output before enabling commands. The server badge
  // can arrive while the console is still opening.
  var state = "disconnected", verified = false, accessDenied = false;
  function showStatus(label, tone) {
    if (!statusBox) return;
    statusBox.className = "connection-status connection-status--" + state;
    var marker = statusBox.querySelector(".marker");
    if (marker) marker.className = "marker marker--sm marker--" + tone;
    statusBox.querySelector("span:last-child").textContent = label;
  }
  function showError(message) {
    if (!errorBox) return;
    errorBox.textContent = message || "";
    errorBox.hidden = !message;
  }
  function ready() { return state === "connected" && verified && !accessDenied && running && mode !== "logs"; }
  // maxlength silently cuts pasted commands short. Each code point Go
  // counts takes at most two UTF-16 units, so large pastes need no array.
  function tooLong(command) {
    if (command.length <= limit) return false;
    return command.length > 2 * limit || Array.from(command).length > limit;
  }
  function updateControls() {
    if (sendButton && input) {
      var command = input.value.trim(), oversized = tooLong(command);
      input.setAttribute("aria-invalid", String(oversized));
      limitNotice.hidden = !oversized;
      sendButton.disabled = !ready() || !command || oversized;
    }
    quickButtons.forEach(function (button) {
      var needsInput = / $/.test(button.getAttribute("data-console-command"));
      button.disabled = needsInput ? !running || accessDenied : !ready();
    });
  }

  var ACCESS_DENIED = [1008, 4001, 4003, 4401, 4403];
  var socket = null, retries = 0, maxRetries = 10, reconnectTimer = null, stableTimer = null;
  function disconnected(code) {
    clearTimeout(reconnectTimer);
    clearTimeout(stableTimer);
    state = "disconnected";
    verified = false;
    if (code !== undefined && ACCESS_DENIED.indexOf(code) >= 0) {
      accessDenied = true;
      showStatus("No access", "attention");
      showError("You can no longer use this. Reload the page to check your access.");
      if (retryButton) retryButton.hidden = true;
      root.classList.add("console-terminal--blocked");
    } else if (retries < maxRetries) {
      retries += 1;
      showStatus("Disconnected", "attention");
      showError("Connection lost. Reconnecting…");
      // Backing off to 15 seconds keeps trying for about two minutes, past a
      // restart of Ludock or of Docker under it.
      reconnectTimer = setTimeout(connect, Math.min(1000 * Math.pow(2, retries), 15000));
    } else {
      showStatus("Disconnected", "attention");
      showError("Connection lost. Automatic retries have stopped.");
      if (retryButton) retryButton.hidden = false;
    }
    updateControls();
  }
  function connect() {
    if (!socketPath || accessDenied) return;
    if (retryButton) retryButton.hidden = true;
    state = "connecting";
    verified = false;
    showStatus("Connecting…", "active");
    var url = (location.protocol === "https:" ? "wss://" : "ws://") + location.host + socketPath;
    var ws;
    try { ws = new WebSocket(url); } catch (error) { disconnected(); return; }
    socket = ws;
    ws.onopen = function () {
      if (socket !== ws) return;
      state = "connected";
      showStatus("Checking access…", "active");
      showError("");
      // Only a sustained connection starts a fresh retry budget.
      stableTimer = setTimeout(function () { if (socket === ws) retries = 0; }, 30000);
      updateControls();
    };
    ws.onmessage = function (event) {
      if (socket !== ws || typeof event.data !== "string") return;
      var message;
      try { message = JSON.parse(event.data); } catch (error) { message = null; }
      if (!message || typeof message.data !== "string") {
        output("\x1b[31;1m[error] Received an invalid console message\x1b[0m\r\n");
        return;
      }
      if (message.type === "status") {
        var badge = wrapper.querySelector(".server-state");
        var marker = badge.querySelector(".marker");
        badge.className = "server-state server-state--" + message.tone;
        marker.className = "marker marker--sm marker--" + message.tone;
        badge.replaceChildren(marker, " " + message.data);
        return;
      }
      if (!verified) {
        verified = true;
        showStatus("Connected", "ok");
        updateControls();
      }
      receive(message);
    };
    ws.onclose = function (event) {
      if (socket !== ws) return;
      socket = null;
      disconnected(event.code);
    };
    ws.onerror = function () {
      // A close event follows; keep its code so access denials never retry.
      try { ws.close(); } catch (error) { if (socket === ws) { socket = null; disconnected(); } }
    };
  }
  if (retryButton) {
    retryButton.addEventListener("click", function () {
      retries = 0;
      connect();
    });
  }
  window.addEventListener("pagehide", function () {
    var ws = socket;
    socket = null;
    if (ws) ws.close(1000);
  });

  // Commands and per-page history; nothing is written to storage.
  var history = [], cursor = null;
  function setFeedback(message, error) {
    if (!feedback) return;
    feedback.textContent = message || "";
    feedback.hidden = !message;
    feedback.classList.toggle("console-recovery--error", Boolean(error));
    feedback.setAttribute("role", error ? "alert" : "status");
  }
  function sendCommand(text, fromDraft) {
    var command = text.trim();
    if (!command || !ready() || tooLong(command)) return;
    var ws = socket;
    try {
      if (!ws || ws.readyState !== WebSocket.OPEN) throw new Error("closed");
      ws.send(JSON.stringify({ type: "input", data: command }));
      if (ws.readyState !== WebSocket.OPEN) throw new Error("closed");
    } catch (error) {
      setFeedback("Couldn’t confirm the command was sent. Your text is still in the box; check the output before trying again.", true);
      return;
    }
    output("\x1b[33m> " + command + "\x1b[0m\r\n");
    if (history[history.length - 1] !== command) history.push(command);
    if (history.length > 50) history.shift();
    cursor = null;
    if (fromDraft && input) input.value = "";
    setFeedback("Command sent. Check the output for its result.", false);
    updateControls();
  }
  if (form && input) {
    form.addEventListener("submit", function (event) {
      event.preventDefault();
      sendCommand(input.value, true);
    });
    input.addEventListener("input", function () {
      cursor = null;
      setFeedback("");
      updateControls();
    });
    // Up and Down step through commands sent on this page, keeping the draft.
    input.addEventListener("keydown", function (event) {
      if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
      var direction = event.key === "ArrowUp" ? -1 : 1;
      if (history.length === 0 || (!cursor && direction === 1)) return;
      var index = cursor ? cursor.index + direction : history.length - 1;
      event.preventDefault();
      if (index < 0) return;
      var draft = cursor ? cursor.draft : input.value;
      input.value = index >= history.length ? draft : history[index];
      cursor = index >= history.length ? null : { index: index, draft: draft };
      updateControls();
    });
  }
  quickButtons.forEach(function (button) {
    button.addEventListener("click", function () {
      var command = button.getAttribute("data-console-command");
      // A trailing space means the command needs more input, such as a message.
      if (/ $/.test(command) && input) {
        input.value = command;
        cursor = null;
        input.focus();
        input.setSelectionRange(command.length, command.length);
        updateControls();
        return;
      }
      sendCommand(command, false);
    });
  });

  // Without a socket the page already says why.
  if (socketPath) connect();
  updateControls();
})();

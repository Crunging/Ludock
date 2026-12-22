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
  var feedback = document.querySelector("[data-console-feedback]");
  var quickButtons = document.querySelectorAll("[data-console-command]");

  // An upgrade can land between loading ludock.js and this script.
  if (input && !window.ludockCommandDraft) {
    input.disabled = true;
    setFeedback("Reload this page to send commands.", true);
    input = null;
    quickButtons = [];
  }

  var colors = getComputedStyle(document.documentElement);
  var css = function (name, fallback) { return colors.getPropertyValue(name).trim() || fallback; };
  var background = css("--terminal", "#111417");
  var fontFamily = css("--mono", "monospace");
  var terminal = new window.Terminal({
    theme: {
      background: background, foreground: css("--terminal-fg", "#f1f0e9"), cursor: css("--brand", "#ffc15c"),
      cursorAccent: background, selectionBackground: "rgba(255, 193, 92, 0.3)",
      black: background, red: "#ff919b", green: "#93df9f", yellow: "#ffd18b", blue: "#9ab5ff", magenta: "#d0a2ff",
      cyan: "#72dbc5", white: "#f1f0e9", brightBlack: "#9397ae", brightRed: "#ffb0a8", brightGreen: "#a4ecac",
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
  function updateControls(edit) {
    if (sendButton && input) {
      if (edit) setFeedback("");
      var command = window.ludockCommandDraft(input, edit);
      sendButton.disabled = !ready() || !command;
    }
    quickButtons.forEach(function (button) {
      var needsInput = / $/.test(button.getAttribute("data-console-command"));
      button.disabled = needsInput ? !running || accessDenied : !ready();
    });
  }

  var ACCESS_DENIED = [1008, 4001, 4003, 4401, 4403];
  // Reconnecting asks for the log after the last line shown, not all of it
  // again. A line can arrive in pieces, so it counts once it has ended and the
  // other stream isn't partway through one.
  var lastLine = "", started = { stdout: null, stderr: null };
  function noteLines(type, text) {
    if (!(type in started)) return;
    text.split("\n").forEach(function (part, index) {
      if (index > 0) {
        var time = started[type];
        started[type] = null;
        if (started.stdout === null && started.stderr === null && time > lastLine) lastLine = time;
      }
      if (part && started[type] === null) started[type] = (part.match(/^\d{4}-\d\d-\d\dT[\d:.]+Z(?= )/) || [""])[0];
    });
  }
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
    started = { stdout: null, stderr: null };
    showStatus("Connecting…", "active");
    var url = (location.protocol === "https:" ? "wss://" : "ws://") + location.host + socketPath +
      (lastLine && "&since=" + encodeURIComponent(lastLine));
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
        if (input && document.activeElement === input) prepare();
      }
      if (mode === "logs") noteLines(message.type, message.data);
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

  // The server can take a moment to reach the game, so tell it once someone
  // is about to send a command.
  var prepared = 0;
  function prepare() {
    if (mode !== "game" || !ready() || Date.now() - prepared < 20000) return;
    prepared = Date.now();
    socket.send(JSON.stringify({ type: "prepare" }));
  }

  // Commands and per-page history; nothing is written to storage.
  var history = [], cursor = null;
  function setFeedback(message, error) {
    if (!feedback) return;
    feedback.textContent = message || "";
    feedback.hidden = !message;
    feedback.classList.toggle("console-recovery--error", Boolean(error));
    feedback.setAttribute("role", error ? "alert" : "status");
  }
  function sendCommand(command, fromDraft) {
    if (!command || !ready()) return;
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
      sendCommand(window.ludockCommandDraft(input), true);
    });
    input.addEventListener("focus", prepare);
    input.addEventListener("paste", updateControls);
    input.addEventListener("input", function (event) {
      prepare();
      cursor = null;
      updateControls(event);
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
      updateControls(event);
    });
  }
  quickButtons.forEach(function (button) {
    button.addEventListener("pointerenter", prepare);
    button.addEventListener("focus", prepare);
    button.addEventListener("click", function (event) {
      var command = button.getAttribute("data-console-command");
      // A trailing space means the command needs more input, such as a message.
      if (/ $/.test(command) && input) {
        input.value = command;
        cursor = null;
        input.focus();
        input.setSelectionRange(command.length, command.length);
        updateControls(event);
        return;
      }
      sendCommand(command.trim(), false);
    });
  });

  // Without a socket the page already says why.
  if (socketPath) connect();
  updateControls();
})();

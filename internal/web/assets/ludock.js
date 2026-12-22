// Small progressive enhancements; every page works without them.
"use strict";
(function () {
  function onReady(fn) {
    if (document.readyState !== "loading") fn();
    else document.addEventListener("DOMContentLoaded", fn);
  }

  // Show or hide every password field of a form.
  document.addEventListener("change", function (event) {
    var toggle = event.target.closest && event.target.closest("[data-show-passwords]");
    if (!toggle) return;
    var form = toggle.form || document;
    form.querySelectorAll("input[data-password]").forEach(function (input) {
      input.type = toggle.checked ? "text" : "password";
    });
  });

  // Disable a submit button and show its busy label while the form posts.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    var confirmation = form.querySelector("[name=confirmation][data-password]");
    var password = form.querySelector("[name=password]");
    if (confirmation && password && confirmation.value !== password.value) {
      event.preventDefault();
      confirmation.setAttribute("aria-invalid", "true");
      var error = form.querySelector(".login-card__error");
      if (!error) {
        error = document.createElement("div");
        error.className = "login-card__error";
        error.setAttribute("role", "alert");
        form.querySelector("[type=submit]").before(error);
      }
      error.textContent = "Passwords do not match.";
      confirmation.focus();
      return;
    }
    var button = form.querySelector("button[type=submit][data-busy-label]");
    if (button && !form.hasAttribute("hx-post") && !form.hasAttribute("hx-put")) {
      button.disabled = true;
      button.textContent = button.getAttribute("data-busy-label");
    }
  });

  // Live refreshes keep drafts, open disclosures and locally formatted times.
  // Keep open menus only on rows keyed by server, player or backup. A file
  // menu uses its position, which might now belong to another file.
  if (window.htmx) {
    htmx.registerExtension("ludock", {
      htmx_before_morph_attr: function (elt, detail) {
        if (detail.attrName === "hidden" && elt.matches(":is(.server-row, .player-menu, .backup-row__actions) .action-menu__content")) return false;
        if (detail.attrName === "aria-expanded" && elt.matches(":is(.server-row, .backup-row__actions) [data-action-menu] > button, .player-menu > button")) return false;
        if (detail.attrName === "open" && elt.matches("details[data-keep-open]")) return false;
      },
      htmx_before_morph_node: function (elt, detail) {
        var incoming = detail.newNode;
        if (elt.matches?.("details[data-keep-draft][open]") && elt.id === incoming.id) return false;
        if (elt.tagName === "TIME" && elt.getAttribute("datetime") === incoming.getAttribute("datetime") &&
          elt.getAttribute("data-relative") === incoming.getAttribute("data-relative")) return false;
      },
    });
  }

  // Only mirror the job options. Confirmation text, credentials and other
  // form fields never belong on a clipboard or in shell history.
  function commandLine(panel, source, body, options) {
    var line = source && source.dataset.command;
    panel.hidden = !line;
    if (!line) return;
    function enabled(name) {
      var option = options.find(function (o) { return o.name === name; });
      return option ? option.box.checked : body.get(name) === "true";
    }
    if (enabled("warnPlayers")) line += " --warn";
    if (enabled("forceRecreate")) line += " --recreate";
    if (enabled("dataMoved")) line += " --data-moved";
    if (source.hasAttribute("data-backup-default")) {
      if (!enabled("createBackup")) line += " --skip-backup";
    } else if (enabled("createBackup")) line += " --backup";
    panel.querySelector("code").textContent = line;
    panel.querySelector("[data-copy]").dataset.copy = line;
  }

  function restoreCommand() {
    var panel = document.querySelector("form[data-command] .command-line[open]");
    if (!panel) return;
    var form = panel.closest("form");
    commandLine(panel, form, new FormData(form), []);
  }
  document.addEventListener("toggle", function (event) {
    if (event.target.matches(".command-line")) restoreCommand();
  }, true);
  document.addEventListener("change", function (event) {
    if (event.target.name === "warnPlayers") restoreCommand();
  });

  // showConfirm fills the page's confirm dialog from request and opens it;
  // done hears whether it was confirmed and the names of the options ticked.
  function showConfirm(dialog, request, done) {
    var detail = dialog.querySelector("#confirm-dialog-detail");
    var button = dialog.querySelector("[data-confirm-button]");
    var list = dialog.querySelector("[data-confirm-options]");
    var template = dialog.querySelector("template[data-confirm-option]");
    dialog.querySelector("h2").textContent = request.title;
    detail.textContent = request.detail || "";
    detail.hidden = !request.detail;
    list.replaceChildren();
    var boxes = (request.options || []).map(function (option) {
      var node = template.content.firstElementChild.cloneNode(true);
      var box = node.querySelector("input");
      box.checked = !!option.checked;
      node.querySelector("span").textContent = option.label || "";
      node.querySelector("p").textContent = option.help || "";
      list.append(node);
      return { name: option.name, box: box };
    });
    list.hidden = boxes.length === 0;
    var panel = dialog.querySelector(".command-line");
    panel.open = false;
    function updateSelection() {
      commandLine(panel, request.source, request.body, boxes);
      button.disabled = !!request.servers && !boxes.some(function (option) { return option.box.checked; });
    }
    updateSelection();
    list.onchange = updateSelection;
    button.textContent = request.action || "Confirm";
    button.className = request.danger ? "secondary-btn secondary-btn--danger" : "primary-btn";
    dialog.returnValue = "";
    dialog.addEventListener("close", function () {
      done(dialog.returnValue === "confirm", boxes.filter(function (option) { return option.box.checked; })
        .map(function (option) { return option.name; }));
    }, { once: true });
    dialog.showModal();
  }

  // ludockConfirm asks in the page's dialog, or the browser's without it,
  // and resolves with whether the person confirmed.
  window.ludockConfirm = function (request) {
    var dialog = document.getElementById("confirm-dialog");
    if (!dialog || !dialog.showModal) return Promise.resolve(window.confirm(request.detail));
    return new Promise(function (resolve) { showConfirm(dialog, request, resolve); });
  };

  // Either response can arrive first. Zero means the time is unknown.
  function playerStatus(controls) {
    var live = document.querySelector("#detail-live[data-disconnect]");
    if (live && Number(live.dataset.stateSince) >= Number(controls.dataset.stateSince)) return live;
  }

  document.addEventListener("htmx:after:swap", function () {
    var choice = document.querySelector("fieldset[data-warn-choice]");
    var live = choice && playerStatus(choice);
    if (!live) return;
    choice.disabled = choice.hidden = !live.dataset.warnPlayers;
    restoreCommand();
    var form = choice.form, note = form.querySelector("[data-player-disconnect]");
    var message = live.dataset.disconnect;
    choice.toggleAttribute("data-expect-stopped", !message);
    if (note) {
      note.hidden = !message;
      note.textContent = message;
    } else if (form.dataset.updateDetail != null) {
      form.dataset.confirmDetail = (message ? message + " " : "") + form.dataset.updateDetail;
    }
  });

  // Capture the form's warning before a live refresh can change it while
  // the owner is deciding whether to confirm.
  document.addEventListener("htmx:config:request", function (event) {
    var ctx = event.detail.ctx;
    if (ctx.request.form?.querySelector("[data-expect-stopped]")) ctx.request.body.set("expectedStopped", "true");
  });

  // hx-confirm asks in the page's own dialog instead of the browser's. htmx
  // has built the request by then, so a ticked option joins its body.
  var confirming = null;
  document.addEventListener("htmx:confirm", function (event) {
    var dialog = document.getElementById("confirm-dialog");
    var ctx = event.detail.ctx, elt = ctx.sourceElement;
    if (!dialog || !dialog.showModal) return;
    event.preventDefault();
    var detail = elt.getAttribute("data-confirm-detail") || "", options = [];
    try {
      options = JSON.parse(elt.getAttribute("data-confirm-options") || "[]") || [];
      var backup = elt.closest("[data-backup-disconnect]");
      var live = backup && playerStatus(backup);
      if (backup && !(live ? live.dataset.disconnect : backup.dataset.backupDisconnect)) {
        ctx.request.body.set("expectedStopped", "true");
      }
      if (live) {
        var note = backup.dataset.backupDisconnect;
        if (note && detail.endsWith(note)) detail = detail.slice(0, -note.length).trimEnd();
        if (live.dataset.disconnect) detail += " " + live.dataset.disconnect;
        options = options.filter(function (option) { return option.name !== "warnPlayers"; });
        if (live.dataset.warnPlayers) options = JSON.parse(live.dataset.warnPlayers).concat(options);
      }
    } catch (error) {
      options = [];
    }
    var servers = elt.hasAttribute("data-confirm-servers");
    confirming = elt;
    showConfirm(dialog, { source: elt, body: ctx.request.body, title: ctx.confirm, servers: servers, detail: detail, options: options,
      action: elt.getAttribute("data-confirm-action"), danger: elt.hasAttribute("data-confirm-danger") }, function (confirmed, ticked) {
      confirming = null;
      // An action in a menu closed the menu; focus returns to its button.
      var menu = elt.closest("[data-action-menu]");
      if (menu && elt.closest("[hidden]")) menu.querySelector(":scope > button").focus();
      // htmx holds the element's request queue until it hears either answer.
      if (!confirmed) {
        event.detail.dropRequest();
        return;
      }
      ticked.forEach(function (name) {
        if (servers) ctx.request.body.append("server", name);
        else ctx.request.body.set(name, "true");
      });
      event.detail.issueRequest();
    });
  });

  // data-reveal shows or hides what is typed into the secret field it names.
  // A saved secret is never put in the field, so only new text shows.
  document.addEventListener("click", function (event) {
    var toggle = event.target.closest && event.target.closest("[data-reveal]");
    if (!toggle) return;
    var field = document.getElementById(toggle.getAttribute("data-reveal"));
    if (!field) return;
    var show = field.type === "password";
    field.type = show ? "text" : "password";
    toggle.setAttribute("aria-pressed", show ? "true" : "false");
    toggle.textContent = show ? "Hide what you typed" : "Show what you typed";
  });

  // data-dialog-close closes its native dialog.
  document.addEventListener("click", function (event) {
    var closer = event.target.closest && event.target.closest("[data-dialog-close]");
    if (closer) {
      var parent = closer.closest("dialog");
      if (parent) {
        event.preventDefault();
        parent.close();
      }
    }
  });

  // htmx buttons (or a form's submit button) show their busy label and stay
  // disabled while the request runs. The request remembers its button, which
  // a refresh may replace meanwhile.
  function busyButton(elt) {
    if (!elt || !elt.matches) return null;
    if (elt.matches("button[data-busy-label]")) return elt;
    return elt.matches("form") ? elt.querySelector("button[type=submit][data-busy-label]") : null;
  }
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx, button = busyButton(ctx.sourceElement);
    if (!button || button.hasAttribute("data-idle-label")) return;
    ctx.busyFocus = document.activeElement === button;
    ctx.idleContents = Array.from(button.childNodes);
    button.setAttribute("data-idle-label", button.textContent);
    button.textContent = button.getAttribute("data-busy-label");
    button.disabled = true;
    ctx.busyButton = button;
  });
  // A form marked data-lock-while-saving can't change while it saves, since
  // the response replaces it: text fields turn read-only (still focusable and
  // sent) and its other controls ignore input. Focus returns to the same
  // field of the form that comes back. A control inside the form whose own
  // request replaces it is marked too; other requests from inside it, such
  // as a live preview, don't lock it.
  function lockForm(form, locked) {
    form.toggleAttribute("data-saving", locked);
    form.querySelectorAll("input, textarea").forEach(function (field) {
      if (locked && !field.readOnly) {
        field.readOnly = true;
        field.ludockLocked = true;
      } else if (!locked && field.ludockLocked) {
        field.readOnly = false;
        delete field.ludockLocked;
      }
    });
  }
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx, source = ctx.sourceElement;
    var form = source && source.matches && source.matches("[data-lock-while-saving]") && source.closest("form[data-lock-while-saving]");
    if (!form || form.hasAttribute("data-saving")) return;
    lockForm(form, true);
    ctx.lockedForm = form;
  });
  document.addEventListener("htmx:before:swap", function (event) {
    var ctx = event.detail.ctx, form = ctx.lockedForm, active = document.activeElement;
    if (form && form.id && active && form.contains(active)) ctx.lockedFocus = { form: form.id, name: active.name,
      value: /^(checkbox|radio)$/.test(active.type) ? active.value : null };
  });
  document.addEventListener("htmx:finally:request", function (event) {
    var ctx = event.detail.ctx, form = ctx.lockedForm, focus = ctx.lockedFocus;
    if (!form) return;
    lockForm(form, false);
    if (!focus || form.isConnected) return;
    setTimeout(function () {
      var current = document.activeElement, replacement = document.getElementById(focus.form);
      if (!replacement || (current && current !== document.body)) return;
      // The same field, else Save, else the first field that can take focus.
      var fields = Array.prototype.filter.call(replacement.elements, function (field) { return !field.disabled && field.type !== "hidden"; });
      fields.filter(function (field) { return focus.name && field.name === focus.name && (focus.value === null || field.value === focus.value); })
        .concat(fields.filter(function (field) { return field.type === "submit"; }), fields)
        .some(function (field) {
          field.focus();
          return document.activeElement === field;
        });
    });
  });
  ["click", "mousedown", "keydown"].forEach(function (type) {
    document.addEventListener(type, function (event) {
      var target = event.target, control = target.closest && target.closest("form[data-saving] :is(button, select, input, textarea)");
      if (!control) return;
      var text = control.tagName === "TEXTAREA" || (control.tagName === "INPUT" && !/^(checkbox|radio|file)$/.test(control.type));
      if (type === "keydown" ? event.key === "Enter" && control.tagName !== "TEXTAREA" || control.tagName === "SELECT" && event.key !== "Tab"
        : type === "mousedown" ? control.tagName === "SELECT" : !text) {
        event.preventDefault();
        event.stopPropagation();
      }
    }, true);
  });

  // Restore busy buttons, and close a dialog after its htmx form succeeds.
  document.addEventListener("htmx:finally:request", function (event) {
    var ctx = event.detail.ctx, button = ctx.busyButton;
    if (button && button.hasAttribute("data-idle-label")) {
      button.replaceChildren(...ctx.idleContents);
      button.removeAttribute("data-idle-label");
      button.disabled = false;
      if (button.matches("[data-save-changes]") && button.form) updateSave(button);
      if (button.form) confirmations(button.form);
      if (ctx.response?.status >= 400 && button.closest("#backup-list")) htmx.trigger(button, "backups-changed");
    }
    // Disabling a button takes focus from it, and a response can replace it.
    if (ctx.busyFocus) setTimeout(function () {
      var control = button.isConnected ? button : button.id && document.getElementById(button.id);
      if (control && (!document.activeElement || document.activeElement === document.body)) control.focus();
    });
    var form = ctx.request.form;
    if (ctx.response && ctx.response.status < 400 && form && form.matches("dialog form[data-close-on-success]")) {
      form.closest("dialog").close();
    }
  });

  // Timed polls wait while the tab is hidden, as the event stream does.
  // Showing the tab again refreshes the live server views that missed a poll.
  function timed(ctx) {
    return !!ctx.sourceEvent && ctx.sourceEvent.type === "every";
  }
  var missedPoll = false;
  document.addEventListener("htmx:config:request", function (event) {
    var target = event.detail.ctx.target;
    if (target?.id === "server-switcher" && !target.closest("details").open) {
      event.preventDefault();
      return;
    }
    if (document.hidden && timed(event.detail.ctx)) {
      missedPoll = true;
      event.preventDefault();
    }
  });
  document.addEventListener("visibilitychange", function () {
    if (!document.hidden && missedPoll && window.htmx) {
      missedPoll = false;
      htmx.trigger(document.body, "servers-changed");
    }
  });

  // Session expiry or revocation sends the browser to sign in again, then back here.
  window.ludockSignIn = function () {
    window.location.assign("/login?next=" + encodeURIComponent(window.location.pathname + window.location.search));
  };
  document.addEventListener("htmx:response:error", function (event) {
    if (event.detail.ctx.response.status === 401) window.ludockSignIn();
  });

  // data-shown-by="checkbox-id" shows an element while the box is checked and
  // data-hidden-by hides it; data-shown-when="field=value" shows it while the
  // form's field has that value, or one of "a|b". A radio's siblings change
  // too, without their own events.
  function toggles(input) {
    var inputs = input.type === "radio" && input.form ? input.form.querySelectorAll('input[type=radio][name="' + input.name + '"]') : [input];
    inputs.forEach(function (box) {
      if (!box.id) return;
      document.querySelectorAll('[data-shown-by="' + box.id + '"]').forEach(function (element) { element.hidden = !box.checked; });
      document.querySelectorAll('[data-hidden-by="' + box.id + '"]').forEach(function (element) { element.hidden = box.checked; });
    });
    if (!input.form || !input.name) return;
    input.form.querySelectorAll("[data-shown-when]").forEach(function (element) {
      var rule = element.getAttribute("data-shown-when").split("=");
      if (rule[0] !== input.name) return;
      var field = input.form.elements[rule[0]];
      element.hidden = !field || rule[1].split("|").indexOf(field.value) < 0;
    });
  }
  document.addEventListener("change", function (event) {
    if (event.target.matches && event.target.matches("input, select")) toggles(event.target);
  });

  // Browsers flatten a multiline paste before the input event. Keep the
  // draft, but don't let Enter send it in place of the rejected paste.
  var rejectedPastes = new WeakMap();
  function commandDraft(field, edit) {
    var error = document.getElementById(field.getAttribute("aria-errormessage"));
    if (edit?.type === "paste") {
      var paste = edit.clipboardData?.getData("text/plain") || "";
      if (/[\r\n\u2028\u2029]/.test(paste.trim())) {
        edit.preventDefault();
        if (!rejectedPastes.has(field)) rejectedPastes.set(field, error.textContent);
        error.textContent = "Paste one command at a time. Edit the draft or paste a single line to continue.";
      }
    } else if (edit && rejectedPastes.has(field)) {
      error.textContent = rejectedPastes.get(field);
      rejectedPastes.delete(field);
    }
    // Each code point Go counts uses one or two UTF-16 units.
    var text = field.value.trim(), limit = Number(field.dataset.commandLimit || field.dataset.maxCommand);
    var fits = text.length <= limit || (text.length <= limit * 2 && Array.from(text).length <= limit);
    var valid = fits && !rejectedPastes.has(field);
    error.hidden = valid;
    field.setAttribute("aria-invalid", String(!valid));
    return valid ? text : null;
  }
  window.ludockCommandDraft = commandDraft;
  ["input", "paste"].forEach(function (type) {
    document.addEventListener(type, function (event) {
      if (event.target.matches?.("[data-command-limit]")) commandDraft(event.target, event);
    });
  });
  // Timing previews never need the command. A large paste can exceed the
  // form limit before the server gets a chance to return the draft.
  document.addEventListener("htmx:config:request", function (event) {
    var ctx = event.detail.ctx, form = ctx.request.form, body = ctx.request.body;
    if (form?.id !== "schedule-form" || !body.has("command")) return;
    if (ctx.sourceElement !== form || body.get("action") !== "command") {
      body.delete("command");
      return;
    }
    var field = form.elements.command, command = commandDraft(field);
    if (command === null) {
      event.preventDefault();
      field.focus();
    } else {
      body.set("command", command);
    }
  });

  // Schedule forms: day presets and the browser's time zone.
  var localTimezone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  document.addEventListener("click", function (event) {
    var preset = event.target.closest && event.target.closest("button[data-days]");
    if (preset && preset.form) {
      var days = preset.getAttribute("data-days").split(", ");
      preset.form.querySelectorAll("input[name=days]").forEach(function (box) { box.checked = days.indexOf(box.value) >= 0; });
      preset.form.querySelectorAll("button[data-days]").forEach(function (other) { other.setAttribute("aria-pressed", String(other === preset)); });
      preset.form.dispatchEvent(new Event("change", { bubbles: true }));
    }
  });
  function timezones(root) {
    (root || document).querySelectorAll("input[data-default-local-timezone]").forEach(function (input) {
      // A zone other than the browser's is shown, not tucked away.
      var disclosure = input.closest("details");
      if (input.value && input.value !== localTimezone && disclosure) disclosure.open = true;
      if (input.value) return;
      input.value = localTimezone;
      if (input.form) input.form.dispatchEvent(new Event("change", { bubbles: true }));
    });
    (root || document).querySelectorAll("datalist[data-timezones]").forEach(function (list) {
      if (list.options.length || !Intl.supportedValuesOf) return;
      var zones = Intl.supportedValuesOf("timeZone");
      if (zones.indexOf("UTC") < 0) zones.push("UTC");
      zones.sort().forEach(function (zone) {
        var option = document.createElement("option");
        option.value = zone;
        list.appendChild(option);
      });
    });
  }

  // data-confirm-value="name" keeps the form's submit button disabled until
  // the field matches, and says so once what is typed can't become the name.
  function confirmations(root, left) {
    (root || document).querySelectorAll("input[data-confirm-value]").forEach(function (input) {
      var name = input.getAttribute("data-confirm-value");
      var button = input.form && input.form.querySelector("button[type=submit]");
      if (button) button.disabled = button.hasAttribute("data-idle-label") || input.value !== name;
      var wrong = input.value !== "" && input.value !== name && (input === left || name.indexOf(input.value) !== 0);
      var note = input.parentElement.querySelector("[data-confirm-mismatch]");
      if (wrong && !note) {
        note = document.createElement("small");
        note.className = "field-error";
        note.setAttribute("data-confirm-mismatch", "");
        note.setAttribute("role", "status");
        note.textContent = "The name must match exactly, including capitals and spaces.";
        input.after(note);
      }
      if (note) note.hidden = !wrong;
      input.setAttribute("aria-invalid", wrong ? "true" : "false");
    });
  }
  document.addEventListener("input", function (event) {
    if (event.target.matches && event.target.matches("input[data-confirm-value]")) confirmations(event.target.form);
  });
  document.addEventListener("change", function (event) {
    if (event.target.matches && event.target.matches("input[data-confirm-value]")) confirmations(event.target.form, event.target);
  });

  // History dates: a datetime-local field (local time) edits the hidden
  // Unix-millisecond field it names. An unchanged field keeps the exact
  // instant, which matters when a local time repeats as daylight saving ends.
  function localInput(ms) {
    var date = new Date(ms);
    var local = new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, -1);
    return local.replace(/\.000$/, "").replace(/:00$/, "");
  }
  function msFields(root) {
    (root || document).querySelectorAll("input[data-ms-field]").forEach(function (input) {
      var hidden = input.form && input.form.elements[input.getAttribute("data-ms-field")];
      var ms = hidden && Number(hidden.value);
      if (hidden && hidden.value && isFinite(ms)) {
        input.value = localInput(ms);
        input.step = input.value.indexOf(".") >= 0 ? "0.001" : input.value.length > 16 ? "1" : "60";
      }
    });
  }
  document.addEventListener("change", function (event) {
    var input = event.target;
    if (!input.matches || !input.matches("input[data-ms-field]") || !input.form) return;
    var hidden = input.form.elements[input.getAttribute("data-ms-field")];
    var ms = new Date(input.value).getTime();
    hidden.value = input.value && isFinite(ms) ? String(ms) : "";
  });
  document.addEventListener("submit", function (event) {
    var form = event.target;
    var from = form.elements && form.elements.from, to = form.elements && form.elements.to;
    if (!from || !to || !from.value || !to.value || Number(from.value) <= Number(to.value)) return;
    event.preventDefault();
    var error = form.querySelector("[data-range-error]");
    if (!error) {
      error = document.createElement("p");
      error.className = "alert alert--error";
      error.setAttribute("role", "alert");
      error.setAttribute("data-range-error", "");
      form.querySelector(".inline-actions").before(error);
    }
    error.textContent = "The start date must be before the end date.";
  }, true);

  // GET forms with data-compact-query leave empty fields out of the URL.
  document.addEventListener("submit", function (event) {
    var form = event.target;
    if (event.defaultPrevented || !form.matches || !form.matches("form[data-compact-query]")) return;
    Array.prototype.forEach.call(form.elements, function (field) {
      if (field.name && !field.value) {
        field.disabled = true;
        setTimeout(function () { field.disabled = false; }, 0);
      }
    });
  });

  // Custom access: any choice includes seeing the server, changing files
  // includes reading them, and unticking seeing the server clears the rest.
  // The server applies the same rules when saving.
  document.addEventListener("change", function (event) {
    var box = event.target;
    var fieldset = box.closest && box.closest("[data-custom-access]");
    if (!fieldset || box.type !== "checkbox") return;
    var find = function (value) { return fieldset.querySelector('input[value="' + value + '"]'); };
    if (box.checked) {
      if (find("server.view")) find("server.view").checked = true;
      if (box.value === "files.write" && find("files.read")) find("files.read").checked = true;
    } else if (box.value === "server.view") {
      fieldset.querySelectorAll("input[type=checkbox]").forEach(function (other) { other.checked = false; });
    } else if (box.value === "files.read" && find("files.write")) {
      find("files.write").checked = false;
    }
  });
  document.addEventListener("click", function (event) {
    // data-fill="input-id" with data-fill-value sets that field and focuses it.
    var fill = event.target.closest && event.target.closest("[data-fill]");
    if (fill) {
      var field = document.getElementById(fill.getAttribute("data-fill"));
      if (field) {
        field.value = fill.getAttribute("data-fill-value");
        field.focus();
        field.dispatchEvent(new Event("input", { bubbles: true }));
      }
    }
  });

  // A live refresh must keep both the dialog and the control that opened it.
  function blockingDialog(target) {
    var open = target.querySelector("dialog[open]");
    if (!open && confirming && target.contains(confirming)) return document.getElementById("confirm-dialog");
    return open;
  }

  function refreshOnClose(dialog) {
    if (dialog.hasAttribute("data-refresh-pending")) return;
    dialog.setAttribute("data-refresh-pending", "");
    dialog.addEventListener("close", function () {
      dialog.removeAttribute("data-refresh-pending");
      if (window.htmx) htmx.trigger(document.body, "servers-changed");
    }, { once: true });
  }

  // Don't read the archive folders for a refresh the dialog would discard.
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx;
    if (ctx.target?.id !== "backup-list" || ctx.request.method !== "GET") return;
    var dialog = blockingDialog(ctx.target);
    if (!dialog) return;
    event.preventDefault();
    refreshOnClose(dialog);
  });

  document.addEventListener("htmx:before:swap", function (event) {
    var detail = event.detail, source = detail.ctx.sourceElement;
    for (var index = detail.tasks.length - 1; index >= 0; index--) {
      var task = detail.tasks[index], target = task.target;
      if (!target || target.nodeType !== 1 || task.swapSpec.style === "none") continue;
      var open = blockingDialog(target);
      if (!open || (source.closest && source.closest("dialog") === open)) continue;
      if (task.type !== "main") {
        detail.tasks.splice(index, 1);
        continue;
      }
      event.preventDefault();
      refreshOnClose(open);
      return;
    }
  });

  // A refresh never replaces a select whose choice it didn't see, such as a
  // filter changed while the list was loading. Nor one it wouldn't change,
  // since replacing it closes its open menu.
  function optionKey(option) { return JSON.stringify([option.value, option.text]); }
  document.addEventListener("htmx:before:swap", function (event) {
    var tasks = event.detail.tasks;
    for (var index = tasks.length - 1; index >= 0; index--) {
      var live = tasks[index].target, incoming = tasks[index].fragment.querySelector("select");
      if (tasks[index].type === "main" || !live || live.tagName !== "SELECT" || !incoming || incoming.id !== live.id) continue;
      var chosen = incoming.querySelector("option[selected]") || incoming.querySelector("option");
      var same = Array.from(live.options, optionKey).join() === Array.from(incoming.options, optionKey).join();
      if (chosen && (chosen.value !== live.value || same)) tasks.splice(index, 1);
    }
  });

  // In-page navigation on a server's page (tabs and links that swap
  // #detail-body): only the newest navigation swaps, so a slow earlier response
  // can't replace a later click, and a failed one loads the address as a full
  // page so its error shows. An action follows its work with HX-Location only
  // if nothing navigated since it was sent.
  var navigation = 0;
  function navigates(ctx) {
    return !!ctx.target && ctx.target.id === "detail-body";
  }
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx;
    // A request queued for a view that is gone has nothing left to update.
    if (ctx.target && ctx.target.isConnected === false) {
      event.preventDefault();
      return;
    }
    ctx.navigation = navigates(ctx) ? ++navigation : navigation;
  });
  document.addEventListener("htmx:after:request", function (event) {
    var ctx = event.detail.ctx;
    if (ctx.request.method !== "GET" && ctx.hx.location && ctx.navigation !== navigation) delete ctx.hx.location;
  });
  document.addEventListener("htmx:before:swap", function (event) {
    var ctx = event.detail.ctx;
    if (!navigates(ctx)) return;
    if (ctx.navigation !== navigation) {
      event.preventDefault();
    } else if (ctx.response.status >= 400) {
      event.preventDefault();
      window.location.assign(ctx.request.action);
    }
  });

  // A modified click opens a link's own address in a new tab or window; htmx
  // 4.0.2 cancels it on links it handles, so the click never reaches htmx.
  document.addEventListener("click", function (event) {
    if (!(event.ctrlKey || event.metaKey || event.shiftKey) || !event.target.closest) return;
    if (event.target.closest("a[href][data-htmx-powered]")) event.stopPropagation();
  }, true);

  // Live regions send the ETag of the fragment they show, and the server
  // answers an unchanged fragment with a bodiless 304. Any other swap into or
  // over a region forgets its tag; that handler comes after the others, so it
  // skips swaps they cancelled. A hung timed refresh gives up after 30
  // seconds.
  var shown = {};
  function forget(target) {
    Object.keys(shown).forEach(function (id) {
      var node = shown[id].node;
      if (!node.isConnected || node === target || node.contains(target) || target.contains(node)) delete shown[id];
    });
  }
  document.addEventListener("htmx:config:request", function (event) {
    var ctx = event.detail.ctx, button = ctx.request.submitter || ctx.sourceElement;
    // Keyboard clicks have detail 0 even when Firefox leaves :focus-visible off.
    if (ctx.sourceEvent?.detail === 0 && button?.dataset?.focusRow) ctx.focusRow = button.dataset.focusRow;
    if (ctx.request.method !== "GET" && ctx.request.method !== "HEAD") {
      var csrf = document.querySelector('meta[name="csrf-token"]');
      if (csrf) ctx.request.headers["X-CSRF-Token"] = csrf.content;
    }
    if (ctx.target?.id === "checklist") ctx.request.headers["X-Ludock-Timezone"] = localTimezone;
    if (timed(ctx)) ctx.request.timeout = 30000;
    if (ctx.request.method !== "GET" || ctx.sourceElement !== ctx.target || !ctx.target.id) return;
    // The swap may replace the element, so the request keeps the region's id.
    ctx.region = ctx.target.id;
  });
  // A request may wait in a queue behind one that changes the region, so it
  // names the tag shown when it is sent.
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx, last = ctx.region && shown[ctx.region];
    if (last && last.node === ctx.target) ctx.request.headers["If-None-Match"] = last.tag;
    // Checklist refreshes preserve this node. An action replaces it, so a
    // refresh already in flight would bring back a completed suggestion.
    if (ctx.region === "checklist") ctx.checklistResult = ctx.target.querySelector("#checklist-result");
  });
  // The elements a swap is about to change. A 304 changes none.
  function swapTargets(detail) {
    return detail.tasks.filter(function (task) {
      return task.target && task.target.nodeType === 1 && task.swapSpec.style !== "none";
    }).map(function (task) { return task.target; });
  }
  document.addEventListener("htmx:before:swap", function (event) {
    var ctx = event.detail.ctx, result = ctx.checklistResult;
    // A refresh must leave a pending action disabled. Skipping just the
    // morph would remember the ETag of a list we never showed.
    if (ctx.region === "backup-list" && ctx.target.querySelector("button[data-idle-label]")) event.preventDefault();
    if (result && !result.isConnected) {
      event.preventDefault();
      // Read again in case another admin changed the list during the action.
      if (document.getElementById("checklist-result")) htmx.trigger(document.body, "refresh");
    }
    if (!event.defaultPrevented) swapTargets(event.detail).forEach(forget);
  });
  document.addEventListener("htmx:after:swap", function (event) {
    var ctx = event.detail.ctx, node = ctx.region && document.getElementById(ctx.region);
    if (ctx.region === "server-switcher") filterPicker();
    if (ctx.target && ctx.target.id === "detail-body") {
      var picker = document.getElementById("switch-servers");
      if (picker && !document.querySelector('#tab-overview[aria-current="page"]')) picker.open = false;
    }
    var tag = ctx.response && ctx.response.status === 200 && ctx.response.headers.get("ETag");
    if (tag && node) shown[ctx.region] = { node: node, tag: tag };
  });

  // A request that can't reach Ludock shows a notice at the bottom of the page.
  // Refresh notices clear once anything answers; a notice for a change the user
  // sent stays until the next change answers or it is dismissed. When the
  // connection returns, live views catch up.
  // Firefox fails the requests and event stream a navigation cuts off as if
  // Ludock were unreachable. A navigation that becomes a download stays on
  // the page, so the flag lapses.
  var leaving = false;
  window.addEventListener("beforeunload", function () {
    leaving = true;
    setTimeout(function () { leaving = false; }, 10000);
  });
  var unreachable = null;
  function notice(kind, message) {
    var region = document.querySelector("[data-connection-notice]");
    if (!region) return;
    region.textContent = "";
    unreachable = kind;
    if (!kind) return;
    var alert = document.createElement("div");
    alert.className = "alert alert--" + (kind === "change" ? "error" : "warning");
    var text = document.createElement("p");
    text.textContent = message;
    alert.appendChild(text);
    if (kind === "change") {
      var dismiss = document.createElement("button");
      dismiss.type = "button";
      dismiss.setAttribute("aria-label", "Dismiss");
      dismiss.textContent = "×";
      dismiss.addEventListener("click", function () { notice(null); });
      alert.appendChild(dismiss);
    }
    region.appendChild(alert);
  }
  function catchUp() {
    if (window.htmx) htmx.trigger(document.body, "servers-changed");
  }
  function stream(elt) {
    return !!elt && !!elt.hasAttribute && elt.hasAttribute("hx-sse:connect");
  }
  function failed(ctx) {
    var refresh = !!ctx.region || timed(ctx);
    if (ctx.request.method !== "GET" && !refresh) {
      notice("change", "Ludock didn’t answer, so your change may not have been made. Check your connection, then check the result before trying again.");
    } else if (!refresh) {
      if (unreachable !== "change") notice("refresh", "Can’t reach Ludock. Check your connection and try again.");
    } else if (!unreachable && !document.querySelector("[data-live-status]:not([hidden])")) {
      // A page whose own banner says live updates are disconnected says enough.
      notice("refresh", "Can’t reach Ludock. Showing the last known state until the connection is back.");
    }
  }
  function answered(ctx) {
    if (!unreachable || (unreachable === "change" && (ctx.request.method === "GET" || timed(ctx)))) return;
    var missed = unreachable === "refresh";
    notice(null);
    if (missed) catchUp();
  }
  // htmx reports these on the document when a refresh has replaced the
  // element that sent the request. An error with no response never arrived;
  // the event stream reports its own state.
  document.addEventListener("htmx:after:request", function (event) { answered(event.detail.ctx); });
  document.addEventListener("htmx:error", function (event) {
    var ctx = event.detail.ctx;
    if (ctx && !ctx.response && !stream(ctx.sourceElement) && !leaving) failed(ctx);
  });
  window.addEventListener("online", catchUp);

  // data-expands="id" shows or hides what it controls by marking that
  // element, which outlives the swaps that replace the button.
  function syncExpanders() {
    document.querySelectorAll("[data-expands]").forEach(function (button) {
      var holder = document.getElementById(button.getAttribute("data-expands"));
      button.setAttribute("aria-expanded", holder && holder.hasAttribute("data-expanded") ? "true" : "false");
    });
  }
  document.addEventListener("click", function (event) {
    var button = event.target.closest && event.target.closest("[data-expands]");
    var holder = button && document.getElementById(button.getAttribute("data-expands"));
    if (!holder) return;
    holder.toggleAttribute("data-expanded");
    syncExpanders();
  });
  document.addEventListener("htmx:after:swap", syncExpanders);

  // A Save marked data-save-changes is enabled while its form differs from
  // what the page gave it, or while it is marked data-unsaved. A number
  // field holding something else counts, so Save can say what's wrong.
  function unsavedChange(form) {
    return Array.prototype.some.call(form.elements, function (field) {
      if (field.validity && field.validity.badInput) return true;
      if (field.type === "checkbox" || field.type === "radio") return field.checked !== field.defaultChecked;
      if (field.tagName === "SELECT") {
        var initial = Array.prototype.findIndex.call(field.options, function (option) { return option.defaultSelected; });
        return field.selectedIndex !== Math.max(initial, 0);
      }
      return field.tagName !== "BUTTON" && field.value !== field.defaultValue;
    });
  }
  function updateSave(save) {
    save.disabled = !save.hasAttribute("data-unsaved") && !unsavedChange(save.form);
  }
  ["input", "change"].forEach(function (type) {
    document.addEventListener(type, function (event) {
      var form = event.target.form, save = form && form.querySelector("button[data-save-changes]");
      if (save && !save.hasAttribute("data-idle-label")) updateSave(save);
    });
  });

  // data-autosubmit submits its form on change (a GET form keeps working
  // without scripts through its submit button).
  // A field its form disables while saving loses focus; it gets it back once
  // htmx has swapped the form or re-enabled the field.
  document.addEventListener("change", function (event) {
    var field = event.target;
    if (!field.matches || !field.matches("[data-autosubmit]") || !field.form) return;
    field.form.ludockRefocus = field.id;
    field.form.requestSubmit();
  });
  // A submit event loses how the button was activated. Firefox gives Enter
  // on a link a click count of 1, but still leaves the pointer type empty.
  document.addEventListener("click", function (event) {
    var control = event.target.closest && event.target.closest("[data-focus-after]");
    if (!control) return;
    var source = control.form || control;
    source.ludockRefocus = event.detail === 0 || event.pointerType === "" ? control.dataset.focusAfter : "";
  }, true);
  document.addEventListener("htmx:before:request", function (event) {
    var ctx = event.detail.ctx, source = ctx.sourceElement;
    if (!source || !source.ludockRefocus) return;
    ctx.refocus = source.ludockRefocus;
    delete source.ludockRefocus;
  });
  document.addEventListener("htmx:finally:request", function (event) {
    var id = event.detail.ctx.refocus;
    if (!id) return;
    setTimeout(function () {
      var field = document.getElementById(id);
      if (field && (!document.activeElement || document.activeElement === document.body)) field.focus();
    });
  });

  function refreshDataActions(panel, requested) {
    if (!panel.isConnected) return;
    var live = document.getElementById("detail-live")?.dataset;
    if (!live?.serverActions) return;
    // Show more can see a replacement before the header does. Keep and
    // Restore forms omit the revision here so a draft stays on its original form.
    var revision = panel.dataset.backupRevision;
    var newer = revision && Number(live.backupRevision) > Number(revision);
    if (!newer && live.serverActions === panel.dataset.serverActions) return;
    // Don't chase a stale header if the panel already refreshed for it.
    var actions = live.serverActions + "/" + (live.backupRevision || "");
    if (requested === actions) return;
    // Reading a folder scans the archive. Wait until the result can be shown.
    var dialog = blockingDialog(panel);
    if (dialog) refreshOnClose(dialog);
    else htmx.trigger(panel, "actions-changed", { actions: actions });
  }

  // A panel can finish loading after the header changed. Compare what's
  // on screen even after a 304, since a dialog can defer the panel swap.
  document.addEventListener("htmx:finally:request", function (event) {
    var ctx = event.detail.ctx, id = ctx.target?.id;
    if (id !== "detail-live" && id !== "backups-tab" && id !== "update-panel" && id !== "backup-browser") return;
    var panel = document.querySelector(".section-tab-panel [data-server-actions]");
    // Show more still holds the folder until htmx releases its request.
    if (panel) setTimeout(refreshDataActions, 0, panel, ctx.sourceEvent?.detail?.actions);
  });

  // Disabling Show more while it loads sends keyboard focus back to the page.
  document.addEventListener("htmx:after:swap", function (event) {
    var ctx = event.detail.ctx;
    if (ctx.focusRow == null || document.activeElement !== document.body) return;
    var row = ctx.target.querySelectorAll(".file-row")[ctx.focusRow];
    if (!row) return;
    var control = row.querySelector(row.closest("[data-selecting]") ? "[data-file-select]" : "a, button");
    if (!control) row.tabIndex = -1;
    (control || row).focus();
  });

  // Dialogs swapped in with data-open-on-load open as modals and leave the
  // page when closed.
  function openDialogs(root) {
    var dialogs = root && root.matches && root.matches("dialog[data-open-on-load]") ? [root]
      : (root || document).querySelectorAll("dialog[data-open-on-load]");
    Array.prototype.forEach.call(dialogs, function (dialog) {
      if (dialog.open || !dialog.isConnected || !dialog.showModal) return;
      // Focus goes back where the dialog was opened from, or to the menu
      // button when that was an action in a menu that has closed since.
      var opener = document.activeElement;
      dialog.addEventListener("close", function () {
        dialog.remove();
        var focused = document.activeElement;
        if (focused && focused !== document.body && focused.getClientRects().length) return;
        var menu = opener && opener.closest && opener.closest("[data-action-menu]");
        var target = opener && opener.isConnected && opener.getClientRects().length ? opener : menu && menu.isConnected && menu.querySelector(":scope > button");
        if (target) target.focus();
      }, { once: true });
      dialog.showModal();
    });
  }

  // Copy buttons: data-copy="text". The button's own markup, such as an
  // icon, comes back after the confirmation, even after repeated clicks.
  // Browsers offer the clipboard API only to HTTPS and localhost, not to
  // Ludock opened at a LAN address over plain HTTP, so copying falls back to
  // the older copy command there.
  function copyText(text, button) {
    var fallback = function () {
      var area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      // An open dialog makes the rest of the page inert, so text outside it
      // can't be selected.
      (button.closest("dialog") || document.body).appendChild(area);
      area.select();
      var copied = false;
      try { copied = document.execCommand("copy"); } catch (error) {}
      area.remove();
      button.focus();
      return copied ? Promise.resolve() : Promise.reject(new Error("copy failed"));
    };
    if (!navigator.clipboard || !window.isSecureContext) return fallback();
    return navigator.clipboard.writeText(text).catch(fallback);
  }
  var copyIdle = new WeakMap();
  document.addEventListener("click", function (event) {
    var button = event.target.closest && event.target.closest("[data-copy]");
    if (!button) return;
    event.preventDefault();
    copyText(button.getAttribute("data-copy"), button).then(function () {
      if (!copyIdle.has(button)) copyIdle.set(button, { html: button.innerHTML });
      var idle = copyIdle.get(button);
      clearTimeout(idle.timer);
      button.textContent = button.getAttribute("data-copied-label") || "Copied";
      idle.timer = setTimeout(function () {
        button.innerHTML = idle.html;
        copyIdle.delete(button);
      }, 1500);
    }, function () {});
  });

  // Local, relative times for <time data-relative>.
  var relative = window.Intl && Intl.RelativeTimeFormat ? new Intl.RelativeTimeFormat(undefined, { numeric: "auto" }) : null;
  var dateTime = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
  var dateOnly = new Intl.DateTimeFormat(undefined, { dateStyle: "medium" });
  function calendarDay(timestamp) {
    var date = new Date(timestamp);
    return Date.UTC(date.getFullYear(), date.getMonth(), date.getDate()) / 86400000;
  }
  function relativeText(timestamp, now) {
    var elapsed = now - timestamp, distance = Math.abs(elapsed);
    if (!relative) return dateTime.format(timestamp);
    if (distance < 60000) return elapsed >= 0 ? "just now" : "in under a minute";
    if (distance < 3600000) return relative.format(-Math.round(elapsed / 60000), "minute");
    if (distance < 86400000) return relative.format(-Math.round(elapsed / 3600000), "hour");
    // "Yesterday" and "tomorrow" name a date, not a number of hours.
    if (distance < 7 * 86400000) return relative.format(calendarDay(timestamp) - calendarDay(now), "day");
    return dateOnly.format(timestamp);
  }
  function formatTimes(root) {
    var now = Date.now();
    (root || document).querySelectorAll("time[datetime]").forEach(function (element) {
      var timestamp = Date.parse(element.getAttribute("datetime"));
      if (isNaN(timestamp)) return;
      var mode = element.getAttribute("data-relative");
      element.title = dateTime.format(timestamp);
      if (mode === "date") {
        element.textContent = dateOnly.format(timestamp);
      } else if (mode === "sentence" || mode === "plain") {
        var text = relativeText(timestamp, now);
        element.textContent = mode === "sentence" ? text.charAt(0).toUpperCase() + text.slice(1) : text;
      } else {
        element.textContent = dateTime.format(timestamp);
      }
    });
  }
  setInterval(function () { formatTimes(); }, 30000);
  // Swapped content is formatted in the same task that inserts it, before
  // the browser paints or an observer sees it.
  document.addEventListener("htmx:before:settle", function () { formatTimes(); });

  // A link to part of a page lands there even when regions above it load
  // afterwards and push it down, which browsers without scroll anchoring,
  // such as Safari, leave alone. It stops once the person scrolls or types.
  (function () {
    var target = null;
    try { if (location.hash.length > 1) target = document.getElementById(decodeURIComponent(location.hash.slice(1))); } catch (error) {}
    if (!target) return;
    var follow = true;
    function stop() { follow = false; }
    ["wheel", "touchstart", "keydown", "mousedown"].forEach(function (name) {
      window.addEventListener(name, stop, { once: true, passive: true });
    });
    setTimeout(stop, 10000);
    document.addEventListener("htmx:after:settle", function () {
      if (follow && target.isConnected) target.scrollIntoView({ block: "start" });
    });
  })();

  // Resource charts: a crosshair follows the pointer, or the arrow keys on a
  // focused chart, and reads out the nearest sample in every chart of the
  // section, so CPU and memory show the same minute.
  var clock = new Intl.DateTimeFormat(undefined, { timeStyle: "short" });
  function chartPoints(chart) {
    return JSON.parse(chart.getAttribute("data-points") || "[]");
  }
  function nearestIndex(points, at) {
    var best = -1;
    points.forEach(function (point, index) {
      if (best < 0 || Math.abs(point[0] - at) < Math.abs(points[best][0] - at)) best = index;
    });
    return best;
  }
  function readOut(section, at) {
    section.querySelectorAll(".resource-chart").forEach(function (chart) {
      var points = chartPoints(chart), step = Number(chart.dataset.step);
      var start = Number(chart.dataset.start), span = Number(chart.dataset.span);
      var cursor = chart.querySelector(".resource-chart__cursor"), readout = chart.querySelector(".resource-chart__readout");
      var index = at === null ? -1 : nearestIndex(points, at);
      // The pointer is in a gap: show nothing rather than a distant sample.
      if (index < 0 || Math.abs(points[index][0] - at) > 1.5 * step) {
        cursor.hidden = readout.hidden = true;
        return;
      }
      var point = points[index], left = (point[0] - start) / span * 100;
      var value = document.createElement("strong");
      value.textContent = point[1];
      var time = document.createElement("span");
      time.textContent = step > 60000 && clock.formatRange ? clock.formatRange(point[0], point[0] + step) : clock.format(point[0]);
      readout.replaceChildren(value, time);
      if (point[2]) {
        var peak = document.createElement("span");
        peak.textContent = point[2];
        readout.append(peak);
      }
      cursor.style.left = readout.style.left = left + "%";
      readout.classList.toggle("resource-chart__readout--flip", left > 55);
      cursor.hidden = readout.hidden = false;
    });
  }
  function pointerAt(plot, event) {
    var chart = plot.closest(".resource-chart"), box = plot.getBoundingClientRect();
    var share = Math.min(1, Math.max(0, (event.clientX - box.left) / box.width));
    return Number(chart.dataset.start) + share * Number(chart.dataset.span);
  }
  var readingSection = null;
  function followPointer(event) {
    var plot = event.target.closest && event.target.closest(".resource-chart__plot");
    var section = plot && plot.closest(".resource-history");
    if (readingSection && readingSection !== section) readOut(readingSection, null);
    readingSection = section;
    if (section) readOut(section, pointerAt(plot, event));
  }
  document.addEventListener("pointermove", followPointer);
  document.addEventListener("pointerdown", followPointer);
  document.addEventListener("focusin", function (event) {
    var plot = event.target.closest && event.target.closest(".resource-chart__plot");
    if (!plot) return;
    var points = chartPoints(plot.closest(".resource-chart"));
    plot.readingAt = points.length ? points[points.length - 1][0] : null;
    readOut(plot.closest(".resource-history"), plot.readingAt);
  });
  // A refresh hides the readout of a chart that keeps focus.
  document.addEventListener("htmx:after:swap", function () {
    var plot = document.activeElement;
    if (plot?.matches(".resource-chart__plot") && plot.readingAt) readOut(plot.closest(".resource-history"), plot.readingAt);
  });
  document.addEventListener("focusout", function (event) {
    var plot = event.target.closest && event.target.closest(".resource-chart__plot");
    if (plot) readOut(plot.closest(".resource-history"), null);
  });
  document.addEventListener("keydown", function (event) {
    var plot = event.target.closest && event.target.closest(".resource-chart__plot");
    var moves = { ArrowLeft: -1, ArrowRight: 1, Home: -Infinity, End: Infinity };
    if (!plot || !(event.key in moves) || plot.readingAt === null) return;
    event.preventDefault();
    var points = chartPoints(plot.closest(".resource-chart"));
    var index = Math.min(points.length - 1, Math.max(0, nearestIndex(points, plot.readingAt) + moves[event.key]));
    plot.readingAt = points[index][0];
    readOut(plot.closest(".resource-history"), plot.readingAt);
  });

  // data-clear-filters="form-id" empties a filter form and applies it.
  document.addEventListener("click", function (event) {
    var clear = event.target.closest && event.target.closest("[data-clear-filters]");
    var form = clear && document.getElementById(clear.getAttribute("data-clear-filters"));
    if (!form) return;
    Array.prototype.forEach.call(form.elements, function (field) {
      if (field.tagName === "SELECT") field.selectedIndex = 0;
      else if (field.type === "search" || field.type === "text") field.value = "";
    });
    form.requestSubmit();
    var first = form.querySelector("input[type=search], input[type=text]");
    if (first) first.focus();
  });

  // Disclosure menus: [data-action-menu] > button + content.
  document.addEventListener("click", function (event) {
    var trigger = event.target.closest && event.target.closest("[data-action-menu] > button");
    document.querySelectorAll("[data-action-menu]").forEach(function (menu) {
      var button = menu.querySelector(":scope > button");
      var content = menu.querySelector(".action-menu__content");
      var open = trigger && trigger === button ? button.getAttribute("aria-expanded") !== "true" : false;
      if (!trigger && menu.contains(event.target) && !event.target.closest("[hx-confirm], a")) return;
      button.setAttribute("aria-expanded", open ? "true" : "false");
      content.hidden = !open;
    });
  });
  document.addEventListener("keydown", function (event) {
    if (event.key !== "Escape") return;
    document.querySelectorAll("[data-action-menu] > button[aria-expanded=true]").forEach(function (button) {
      button.setAttribute("aria-expanded", "false");
      button.parentElement.querySelector(".action-menu__content").hidden = true;
      button.focus();
    });
  });

  // Filter only the names and games already visible to this account.
  var pickerSearch = document.getElementById("switch-search");
  function filterPicker() {
    var query = pickerSearch.value.trim().toLowerCase();
    document.querySelectorAll("#server-switcher .server-row").forEach(function (row) {
      var name = row.querySelector(".server-row__name").textContent;
      var game = row.querySelector(".server-row__game").textContent;
      row.hidden = !(name + " " + game).toLowerCase().includes(query);
    });
  }
  if (pickerSearch) {
    pickerSearch.addEventListener("input", filterPicker);
    pickerSearch.addEventListener("keydown", function (event) {
      if (event.isComposing) return;
      if (event.key === "Enter") {
        event.preventDefault();
        document.querySelector("#server-switcher .server-row:not([hidden]) .server-row__name")?.click();
      } else if (event.key === "Escape") {
        event.preventDefault();
        pickerSearch.value = "";
        filterPicker();
        pickerSearch.closest("details").querySelector("summary").focus();
      }
    });
  }
  document.addEventListener("keydown", function (event) {
    if (event.key !== "/" || event.ctrlKey || event.altKey || event.metaKey || event.isComposing ||
      event.target.closest("input, textarea, select, [contenteditable]") || document.querySelector("dialog[open]")) return;
    if (pickerSearch) pickerSearch.closest("details").open = true;
    var search = pickerSearch || document.querySelector("#server-filters input[type=search]");
    if (search && search.getClientRects().length) {
      event.preventDefault();
      search.focus();
      search.select();
    }
  });

  var account = document.querySelector("[data-account-menu]");
  if (account) {
    account.classList.add("ready");
    document.addEventListener("click", function (event) {
      if (account.contains(event.target)) {
        account.setAttribute("aria-expanded", String(account.getAttribute("aria-expanded") !== "true"));
      } else if (!account.parentElement.contains(event.target)) {
        account.setAttribute("aria-expanded", "false");
      }
    });
    document.addEventListener("keydown", function (event) {
      if (event.key === "Escape" && account.getAttribute("aria-expanded") === "true") {
        account.setAttribute("aria-expanded", "false");
        account.focus();
      }
    });
  }

  // Live updates arrive over an event stream, which htmx closes while the tab
  // is hidden and reopens when it shows. A stream that reconnects may have
  // missed events, so live views refresh. htmx retries a stream that drops,
  // but not one that never opened.
  function liveStatus(connected) {
    document.querySelectorAll("[data-live-status]").forEach(function (element) { element.hidden = connected; });
  }
  var streamed = false;
  document.addEventListener("htmx:sse:after:connection", function () {
    liveStatus(true);
    if (streamed) catchUp();
    streamed = true;
  });
  document.addEventListener("htmx:sse:error", function (event) {
    if (event.detail.status === 401) window.ludockSignIn();
    else if (!leaving) liveStatus(false);
  });
  document.addEventListener("htmx:sse:before:message", function (event) {
    if (event.detail.message.event === "expired") window.ludockSignIn();
  });
  document.addEventListener("htmx:finally:request", function (event) {
    var elt = event.detail.ctx.sourceElement;
    if (!stream(elt) || (elt._htmx && elt._htmx.sse)) return;
    if (!leaving) liveStatus(false);
    streamed = true;
    setTimeout(function () { htmx.trigger(elt, "live-retry"); }, 5000);
  });

  // Long lists show their first items until expanded.
  function collapseLists(root) {
    (root || document).querySelectorAll("[data-collapse-after]").forEach(function (list) {
      if (list.dataset.collapsed) return;
      var limit = parseInt(list.getAttribute("data-collapse-after"), 10);
      var items = list.children;
      if (items.length <= limit) return;
      list.dataset.collapsed = "true";
      for (var index = limit; index < items.length; index++) items[index].hidden = true;
      var button = document.createElement("button");
      button.type = "button";
      button.className = "secondary-btn needs-attention__expand";
      button.setAttribute("aria-expanded", "false");
      button.textContent = "Show all " + items.length + " items";
      button.addEventListener("click", function () {
        var expanded = button.getAttribute("aria-expanded") !== "true";
        for (var index = limit; index < items.length; index++) items[index].hidden = !expanded;
        button.setAttribute("aria-expanded", expanded ? "true" : "false");
        button.textContent = expanded ? "Show fewer items" : "Show all " + items.length + " items";
      });
      list.after(button);
    });
  }

  // data-await-restart: Ludock is replacing itself. The page reloads, from
  // whichever version then serves it, once the update has ended, which the
  // polled notice shows by dropping the attribute, or once the health check
  // answers again after it stopped answering during the restart.
  var awaiting = false;
  function awaitRestart() {
    if (awaiting || !document.querySelector("[data-await-restart]")) return;
    awaiting = true;
    var dropped = false;
    setInterval(function () {
      if (!document.querySelector("[data-await-restart]")) {
        window.location.reload();
        return;
      }
      fetch("/api/v1/health", { cache: "no-store" }).then(function (response) {
        if (!response.ok) dropped = true;
        else if (dropped) window.location.reload();
      }, function () { dropped = true; });
    }, 2000);
  }

  // htmx processes each element it adds or morphs.
  document.addEventListener("htmx:after:process", function (event) {
    var root = event.target;
    awaitRestart();
    collapseLists(root);
    confirmations(root);
    timezones(root);
    openDialogs(root);
  });

  onReady(function () {
    // Someone can type or choose a filter before htmx starts listening.
    var filters = document.querySelector("#server-filters, .file-filters");
    if (filters && unsavedChange(filters)) filters.requestSubmit();
    awaitRestart();
    formatTimes();
    collapseLists();
    confirmations();
    timezones();
    msFields();
  });
})();

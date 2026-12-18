package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/Crunging/Ludock/internal/datasize"
)

// Never let a name, a log line or a reply control the user's terminal.
func clean(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Bidi_Control, r) || unicode.IsControl(r) && r != '\n' && r != '\t' {
			return '�'
		}
		return r
	}, text)
}

func value(key string, raw any) string {
	if raw == nil {
		return "–"
	}
	if key == "size" || key == "bytes" || key == "memory" || key == "memoryPeak" || strings.HasSuffix(key, "Bytes") {
		if n, err := strconv.ParseInt(fmt.Sprint(raw), 10, 64); err == nil {
			return datasize.Format(n)
		}
	}
	if strings.HasSuffix(key, "At") || strings.HasSuffix(key, "Since") || key == "at" || key == "waitingUntil" || key == "lastTried" || key == "since" || key == "until" {
		if ts, err := strconv.ParseFloat(fmt.Sprint(raw), 64); err == nil {
			ms := int64(ts)
			if ms == 0 {
				return "–"
			}
			return time.UnixMilli(ms).Local().Format("2006-01-02 15:04:05")
		}
	}
	if raw == "" {
		return "–"
	}
	return singleLine.Replace(clean(fmt.Sprint(raw)))
}

var singleLine = strings.NewReplacer("\n", " ", "\t", " ")
var units = strings.NewReplacer(" M B", " MiB", "Gi B", "GiB", "Cpu ", "CPU ", "Id ", "ID ", "Ip ", "IP ", "Url ", "URL ")

func label(key string) string {
	var b strings.Builder
	for i, r := range key {
		if i != 0 && unicode.IsUpper(r) {
			b.WriteByte(' ')
		}
		if i == 0 {
			r = unicode.ToUpper(r)
		}
		b.WriteRune(r)
	}
	return strings.TrimSuffix(units.Replace(value("", b.String())+" "), " ")
}

func display(w io.Writer, level string, m object) {
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v := m[k]
		if v == nil || v == "" {
			continue
		}
		switch item := v.(type) {
		case object:
			if len(item) > 0 {
				fmt.Fprintf(w, "%s%s\n", level, label(k))
				display(w, level+"  ", item)
			}
		case []any:
			if len(item) == 0 {
				fmt.Fprintf(w, "%s%s\t(none)\n", level, label(k))
				continue
			}
			fmt.Fprintf(w, "%s%s\n", level, label(k))
			for i, child := range item {
				if row, ok := child.(object); ok {
					if i > 0 {
						fmt.Fprintln(w)
					}
					display(w, level+"  ", row)
				} else {
					fmt.Fprintln(w, level+"  "+value(k, child))
				}
			}
		default:
			fmt.Fprintf(w, "%s%s\t%s\n", level, label(k), value(k, v))
		}
	}
}

func (c *command) print(result object) error {
	if c.json {
		out := json.NewEncoder(os.Stdout)
		out.SetEscapeHTML(false)
		return out.Encode(result)
	}
	if c.name == "files preview" && result["kind"] == "text" {
		_, err := fmt.Fprint(os.Stdout, clean(strings.ReplaceAll(field(result, "text"), "\r\n", "\n")))
		return err
	}
	if result["ok"] == true && len(result) == 1 {
		_, err := fmt.Fprintln(os.Stdout, "Done.")
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
	switch c.name {
	case "servers show":
		serverSummary(w, result)
		return w.Flush()
	case "settings show":
		var enabled []string
		for _, d := range items(object{"items": result["notifications"]}) {
			if d["enabled"] == true {
				enabled = append(enabled, field(d, "label"))
			}
		}
		delete(result, "notifications")
		result["alertsTo"] = "None"
		if len(enabled) > 0 {
			result["alertsTo"] = strings.Join(enabled, ", ")
		}
	case "players list":
		delete(result, "keys")
	}
	cols := map[string]string{
		"checklist list":           "key title names",
		"system games":             "name id players console statusCheck warnings",
		"notifications list":       "destination enabled configured delivered failing reason",
		"notifications deliveries": "createdAt destination kind state attempts lastFailure id",
		"users list":               "username role disabled twoFactor passwordSet id",
		"sharing list":             "username level disabled id",
		"schedules list":           "action enabled owner nextRunAt lastResult id",
		"servers list":             "name gameName status online cpuPercent address id",
		"servers resources":        "at cpu cpuPeak memory memoryPeak",
		"servers discover":         "name displayName game image state id",
		"backups list":             "createdAt state size copyState lastCheck keptAt note id",
		"files list":               "name type size modifiedAt",
		"backups browse":           "name type size modifiedAt",
		"activity list":            "createdAt server actor kind status id",
	}[c.name]
	if c.name == "backups list" {
		issues := false
		for _, b := range items(result) {
			switch {
			case b["fromCopy"] == true:
				b["state"] = "using second copy"
			case b["folderAway"] == true:
				b["state"] = "folder unavailable"
			case b["missing"] == true:
				b["state"] = "missing or damaged"
			case b["copyAway"] == true:
				b["state"] = "copies unavailable"
			}
			if b["copying"] == true {
				b["copyState"] = "copying"
				delete(b, "copyError")
			}
			issues = issues || field(b, "copyError") != ""
		}
		if issues {
			cols += " copyError retryAt"
		}
	}
	if c.name == "activity list" && c.flags.Has("audit") {
		cols = "createdAt actor label status target id"
	}
	if cols != "" {
		if c.name == "files list" || c.name == "backups browse" {
			for _, r := range items(object{"items": result["roots"]}) {
				marker := " "
				if r["id"] == result["root"] {
					marker = "*"
				}
				name := field(r, "name")
				if name == "" {
					name = field(r, "path")
				}
				fmt.Fprintf(w, "%s %s  --root %s\n", marker, clean(name), value("id", r["id"]))
			}
		}
		fields := strings.Fields(cols)
		var headers []string
		for _, k := range fields {
			if k == "gameName" {
				headers = append(headers, "GAME")
				continue
			}
			if k == "cpuPercent" {
				headers = append(headers, "CPU %")
				continue
			}
			headers = append(headers, strings.ToUpper(label(k)))
		}
		fmt.Fprintln(w, strings.Join(headers, "\t"))
		for _, row := range items(result) {
			if p, ok := row["players"].(object); ok {
				row["online"] = playerCount(p)
			}
			if c.name == "checklist list" {
				row["names"] = strings.Join(stringList(row["names"]), ", ")
			}
			if row["type"] == "directory" {
				delete(row, "size")
			}
			var values []string
			for _, key := range fields {
				values = append(values, value(key, row[key]))
			}
			fmt.Fprintln(w, strings.Join(values, "\t"))
		}
		if c.name == "files list" || c.name == "backups browse" {
			matched := field(result, "matched")
			if matched == "" {
				matched = field(result, "total")
			}
			if n, _ := strconv.Atoi(matched); n > len(items(result)) {
				fmt.Fprintf(w, "Showing %d of %d items. Use --limit %d to see more.\n", len(items(result)), n, n)
			}
		}
		if c.name == "checklist list" && len(items(result)) == 0 {
			fmt.Fprintln(w, "No setup suggestions.")
		}
		if c.name == "sharing list" {
			if warning := hostWarning(result); warning != "" {
				fmt.Fprintln(w, warning)
			}
		}
		if result["stale"] == true {
			fmt.Fprintln(w, "Docker unavailable. Showing saved servers.")
		}
		for _, note := range stringList(result["paused"]) {
			fmt.Fprintln(w, clean(note))
		}
		if text := field(result, "folderIssue"); text != "" {
			fmt.Fprintln(w, clean(text))
		}
		if next := field(result, "next"); next != "" {
			fmt.Fprintln(w, "Next page: --cursor "+clean(next))
		}
	} else {
		display(w, "", result)
	}
	return w.Flush()
}

func playerCount(players object) string {
	count := field(players, "online")
	if count != "" {
		if max := field(players, "max"); max != "" && max != "0" {
			count += "/" + max
		}
		return count
	}
	if players["running"] == true && players["supported"] == true {
		if players["failed"] == true {
			return "Unknown"
		}
		return "Checking…"
	}
	return ""
}

func serverSummary(w io.Writer, server object) {
	line := func(title string, fields ...string) {
		var parts []string
		for _, f := range fields {
			if f != "" && f != "–" {
				parts = append(parts, value("", f))
			}
		}
		if len(parts) != 0 {
			fmt.Fprintf(w, "%s\t%s\n", title, strings.Join(parts, "  ·  "))
		}
	}
	if server["stale"] == true {
		fmt.Fprintln(w, "Docker unavailable. Showing saved details.")
	}
	if server["sharingPaused"] == true {
		fmt.Fprintln(w, "Sharing paused. Check the game and its data folders.")
	}
	if server["restoreBlocked"] == true {
		fmt.Fprintln(w, "An interrupted restore needs attention.")
	}
	line("Name", field(server, "name"), field(server, "gameName"))
	line("ID", field(server, "id"))
	line("Status", field(server, "status"), field(server, "health"), value("stateSince", server["stateSince"]))
	line("Connect", field(server, "address"))
	line("Note", field(server, "note"))
	players, _ := server["players"].(object)
	line("Players", playerCount(players), strings.Join(stringList(players["names"]), ", "))
	line("Game check", strings.ReplaceAll(field(server, "gameAnswer"), "_", " "), value("answeredAt", server["answeredAt"]))
	if stats, ok := server["resources"].(object); ok {
		memory := field(stats, "memoryMB") + " MiB"
		if stats["memoryLimited"] == true {
			memory += " of " + field(stats, "memoryLimitMB") + " MiB"
		}
		line("Resources", field(stats, "cpuPercent")+"% CPU", memory+" memory")
	}
	if policy, ok := server["monitoring"].(object); ok {
		state := "On"
		switch {
		case policy["maintenance"] == true:
			state = "Maintenance"
		case policy["enabled"] != true:
			state = "Off"
		}
		line("Monitoring", state)
	}
	if backup, ok := server["latestBackup"].(object); ok {
		line("Last backup", value("createdAt", backup["createdAt"]), value("size", backup["size"]))
	}
	if s, ok := server["waitingSchedule"].(object); ok {
		line("Waiting", field(s, "action"), "until "+value("waitingUntil", s["waitingUntil"]))
	}
	if s, ok := server["nextSchedule"].(object); ok {
		line("Next scheduled", field(s, "action"), value("nextRunAt", s["nextRunAt"]))
	}
	if job, ok := server["operation"].(object); ok {
		line("Operation", field(job, "kind"), field(job, "status"), field(job, "id"))
	}
	line("Container", field(server, "container"), field(server, "image"))
	if server["imageUpdate"] == true {
		line("Update", "New image available")
	}
	var ports []string
	for _, p := range items(object{"items": server["ports"]}) {
		port := field(p, "public") + "/" + field(p, "protocol")
		if p["public"] != p["private"] {
			port += " → " + field(p, "private")
		}
		ports = append(ports, port)
	}
	line("Ports", strings.Join(ports, ", "))
}

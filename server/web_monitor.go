package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"html/template"
	"net/http"
	"os"
	"runtime"
	"runtime/pprof"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/beego/beego/v2/core/admin"
	beego "github.com/beego/beego/v2/server/web"
	"github.com/mcmy/nps2/lib/webbase"
	"github.com/mcmy/nps2/server/connection"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Beego's built-in admin controller is private and can only start its own
// listener. Use the same check registry, statistics and metric collectors on
// the listener owned by NPS.
func monitorHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthcheck", monitorHealth)
	mux.HandleFunc("GET /qps", func(w http.ResponseWriter, _ *http.Request) { monitorPage(w, "QPS", beego.StatisticsMap.GetMapData()) })
	mux.HandleFunc("GET /listconf", monitorConfig)
	mux.HandleFunc("GET /prof", monitorProfile)
	// Resolve commands before requests arrive. Beego lazily creates missing namespaces.
	runTask := admin.GetCommand("task", "run")
	listTasks := admin.GetCommand("task", "list")
	mux.HandleFunc("GET /task", func(w http.ResponseWriter, r *http.Request) {
		var content strings.Builder
		if name := r.FormValue("taskname"); name != "" {
			result := runTask.Execute(name)
			if result.IsSuccess() {
				fmt.Fprintln(&content, result.Content)
			} else {
				fmt.Fprintln(&content, result.Error)
			}
		}
		if result := listTasks.Execute(); result.IsSuccess() {
			rows, _ := result.Content.([][]string)
			for _, row := range rows {
				fmt.Fprintln(&content, strings.Join(row, "\t"))
			}
		}
		monitorPage(w, "Tasks", content.String())
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) { monitorPage(w, "NPS monitoring", "") })
	return mux
}

// These field names preserve the Beego v1/v2 health-check JSON contract.
type monitorHealthRow struct {
	Name    string `json:"name"`
	Message string `json:"message"`
	Status  string `json:"status"`
}

func monitorHealth(w http.ResponseWriter, r *http.Request) {
	rows := make([]monitorHealthRow, 0, len(admin.AdminCheckList))
	for name, check := range admin.AdminCheckList {
		row := monitorHealthRow{Name: "success", Message: name, Status: "OK"}
		if err := check.Check(); err != nil {
			row.Name, row.Status = "error", err.Error()
		}
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].Message < rows[j].Message })
	if wantJSON, _ := strconv.ParseBool(r.URL.Query().Get("json")); wantJSON {
		for i := range rows {
			rows[i].Message = template.HTMLEscapeString(rows[i].Message)
			rows[i].Status = template.HTMLEscapeString(rows[i].Status)
		}
		monitorJSON(w, rows)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = monitorHealthTemplate.Execute(w, rows)
}

func monitorConfig(w http.ResponseWriter, r *http.Request) {
	switch r.FormValue("command") {
	case "router":
		tree := beego.BeeApp.PrintTree()
		var content strings.Builder
		methods := tree["Methods"].([]string)
		routes := tree["Data"].(beego.M)
		sort.Strings(methods)
		for _, method := range methods {
			fmt.Fprintln(&content, method)
			for _, row := range *routes[method].(*[][]string) {
				fmt.Fprintln(&content, html.UnescapeString(strings.Join(row, "\t")))
			}
		}
		monitorPage(w, "Routers", content.String())
	case "conf":
		// Show the settings relevant to the listeners without serializing session or XSRF secrets.
		cfg := beego.BConfig
		monitorPage(w, "Configuration", fmt.Sprintf("AppName: %s\nRunMode: %s\nEnableAdmin: %t\nAdminAddr: %s\nAdminPort: %d\nWebIp: %s\nWebPort: %d",
			cfg.AppName, cfg.RunMode, cfg.Listen.EnableAdmin, cfg.Listen.AdminAddr, cfg.Listen.AdminPort, connection.WebIp, connection.WebPort))
	case "filter":
		monitorPage(w, "Filters", webbase.Route+"/captcha/*\tBeforeRouter\tCAPTCHA")
	default:
		_, _ = fmt.Fprint(w, "command not support")
	}
}

func monitorProfile(w http.ResponseWriter, r *http.Request) {
	command := r.FormValue("command")
	switch command {
	case "":
		return
	case "get cpuprof", "get memprof":
		path, err := writeMonitorProfile(r.Context(), command == "get cpuprof")
		if err != nil {
			http.Error(w, "create profile: "+err.Error(), http.StatusInternalServerError)
			return
		}
		monitorPage(w, command, "Created "+path+"\nInspect with: go tool pprof "+path)
		return
	}
	var result bytes.Buffer
	admin.ProcessInput(command, &result)
	if command == "gc summary" && r.FormValue("format") == "json" {
		monitorJSON(w, map[string]string{"Content": template.HTMLEscapeString(result.String())})
		return
	}
	monitorPage(w, command, result.String())
}

// Beego's profile file helpers call log.Fatal if the file cannot be created.
func writeMonitorProfile(ctx context.Context, cpu bool) (path string, err error) {
	pattern := fmt.Sprintf("mem-%d-*.memprof", os.Getpid())
	if cpu {
		pattern = fmt.Sprintf("cpu-%d-*.pprof", os.Getpid())
	}
	file, err := os.CreateTemp(".", pattern)
	if err != nil {
		return "", err
	}
	defer func() {
		if closeErr := file.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(file.Name())
		}
	}()
	if cpu {
		out := bufio.NewWriter(file)
		if err := pprof.StartCPUProfile(out); err != nil {
			return "", err
		}
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
		}
		pprof.StopCPUProfile()
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err := out.Flush(); err != nil {
			return "", err
		}
	} else {
		runtime.GC()
		if err := pprof.WriteHeapProfile(file); err != nil {
			return "", err
		}
	}
	return file.Name(), nil
}

func monitorJSON(w http.ResponseWriter, data any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(data)
}

const monitorNav = `<nav><a href="/healthcheck">Health Check</a> <a href="/metrics">Metrics</a> <a href="/qps">QPS</a> <a href="/listconf?command=conf">Configuration</a> <a href="/listconf?command=router">Routers</a> <a href="/listconf?command=filter">Filters</a> <a href="/task">Tasks</a></nav>`

var monitorTemplate = template.Must(template.New("monitor").Parse(`<!doctype html><title>{{.Title}}</title>` + monitorNav + `<h1>{{.Title}}</h1><pre>{{.Content}}</pre>`))
var monitorHealthTemplate = template.Must(template.New("health").Parse(`<!doctype html><title>Health Check</title>` + monitorNav + `<h1>Health Check</h1><table><thead><tr><th>Name</th><th>Message</th><th>Status</th></tr></thead><tbody>{{range .}}<tr><td>{{.Name}}</td><td>{{.Message}}</td><td>{{.Status}}</td></tr>{{end}}</tbody></table>`))

func monitorPage(w http.ResponseWriter, title string, data any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = monitorTemplate.Execute(w, struct{ Title, Content string }{title, fmt.Sprintf("%+v", data)})
}

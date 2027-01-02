package magpie_test

import (
	"encoding/json"
	"encoding/xml"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/motherlodelab/magpie/api"
	"gopkg.in/yaml.v3"
)

func TestDeployTemplates_Valid(t *testing.T) {
	t.Parallel()

	// 1. systemd units
	svc, err := os.ReadFile("deploy/systemd/magpie.service")
	if err != nil {
		t.Fatal(err)
	}
	svcText := string(svc)
	if !strings.Contains(svcText, "User=magpie") || strings.Contains(svcText, "User=root") {
		t.Errorf("magpie.service must run as User=magpie, never root")
	}
	if strings.Contains(svcText, "NoNewPrivileges=yes") {
		t.Errorf("magpie.service must omit NoNewPrivileges=yes for Chrome sandbox")
	}
	job, err := os.ReadFile("deploy/systemd/magpie-job@.service")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(job), "ExecStart=/usr/bin/magpie run /etc/magpie/jobs/%i.magpie.yaml") {
		t.Errorf("magpie-job@.service must invoke magpie run directly")
	}
	if !strings.Contains(string(job), "ExecStartPost=-:/usr/bin/env sh -c") {
		t.Errorf("magpie-job@.service must prefix sh -c ExecStartPost with -: to disable systemd env substitution")
	}
	backup, err := os.ReadFile("deploy/systemd/magpie-backup.service")
	if err != nil {
		t.Fatal(err)
	}
	backupText := string(backup)
	if !strings.Contains(backupText, "ExecStart=:/usr/bin/env sh -eu -c") {
		t.Errorf("magpie-backup.service must use ExecStart=: to disable systemd env substitution")
	}
	if !strings.Contains(backupText, "+%%Y%%m%%dT%%H%%M%%SZ") {
		t.Errorf("magpie-backup.service must escape systemd date specifiers with %%")
	}
	if strings.Contains(backupText, `'\''`) {
		t.Errorf("magpie-backup.service must not use POSIX '\\'' quote splicing inside systemd single quotes")
	}

	// 2. launchd plist XML
	plistRaw, err := os.ReadFile("deploy/launchd/com.motherlodelab.magpie.plist")
	if err != nil {
		t.Fatal(err)
	}
	var plistAny any
	if err := xml.Unmarshal(plistRaw, &plistAny); err != nil {
		t.Fatalf("launchd plist invalid XML: %v", err)
	}
	if !strings.Contains(string(plistRaw), "--token-file") || strings.Contains(string(plistRaw), "MAGPIE_SERVE_TOKEN") {
		t.Errorf("launchd plist must use --token-file and never embed MAGPIE_SERVE_TOKEN")
	}

	// 3. Windows WinSW XML
	winRaw, err := os.ReadFile("deploy/windows/magpie-winsw.xml")
	if err != nil {
		t.Fatal(err)
	}
	var winSvc struct {
		ID        string `xml:"id"`
		Arguments string `xml:"arguments"`
	}
	if err := xml.Unmarshal(winRaw, &winSvc); err != nil {
		t.Fatalf("magpie-winsw.xml invalid XML: %v", err)
	}
	if winSvc.ID != "magpie" || !strings.Contains(winSvc.Arguments, "--token-file") {
		t.Errorf("magpie-winsw.xml unexpected id/args: %+v", winSvc)
	}

	// 4. Docker Compose & Prometheus YAML
	dcRaw, err := os.ReadFile("deploy/docker/docker-compose.yml")
	if err != nil {
		t.Fatal(err)
	}
	var dc map[string]any
	if err := yaml.Unmarshal(dcRaw, &dc); err != nil {
		t.Fatalf("docker-compose.yml invalid YAML: %v", err)
	}
	if !strings.Contains(string(dcRaw), "--healthcheck") || !strings.Contains(string(dcRaw), "magpie-watch-data:") {
		t.Errorf("docker-compose.yml missing --healthcheck or isolated magpie-watch-data volume")
	}
	promRaw, err := os.ReadFile("deploy/docker/prometheus.yml")
	if err != nil {
		t.Fatal(err)
	}
	var prom map[string]any
	if err := yaml.Unmarshal(promRaw, &prom); err != nil {
		t.Fatalf("prometheus.yml invalid YAML: %v", err)
	}
	if !strings.Contains(string(promRaw), "/run/secrets/magpie_token") {
		t.Errorf("prometheus.yml must reference /run/secrets/magpie_token")
	}

	// 5. docs/server.md mandatory HostGuard reverse proxy rewrite
	srvDoc, err := os.ReadFile("docs/server.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"header_up Host 127.0.0.1:8080", "proxy_set_header Host 127.0.0.1:8080;"} {
		if !strings.Contains(string(srvDoc), want) {
			t.Errorf("docs/server.md missing %q", want)
		}
	}
}

func TestExamples_ExportersAndIntegrations(t *testing.T) {
	t.Parallel()

	// 1. Starter exporters exist and are executable on POSIX.
	exporters := []string{
		"examples/exporters/postgres-copy.sh",
		"examples/exporters/supabase-rest.mjs",
		"examples/exporters/duckdb-parquet.sh",
		"examples/exporters/s3-r2-sink.sh",
	}
	for _, p := range exporters {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		if runtime.GOOS != "windows" && fi.Mode().Perm()&0o111 == 0 {
			t.Errorf("%s must be executable (chmod +x), mode=%o", p, fi.Mode().Perm())
		}
	}

	// 2. n8n workflows parse, connect only declared nodes, and have no hardcoded tokens.
	n8nFiles, err := filepath.Glob("examples/integrations/n8n/*.json")
	if err != nil || len(n8nFiles) < 2 {
		t.Fatalf("n8n workflows glob = %v, %v", n8nFiles, err)
	}
	for _, f := range n8nFiles {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var wf struct {
			Nodes       []struct{ Name string } `json:"nodes"`
			Connections map[string]struct {
				Main [][]struct{ Node string } `json:"main"`
			} `json:"connections"`
		}
		if err := json.Unmarshal(raw, &wf); err != nil {
			t.Fatalf("%s invalid JSON: %v", f, err)
		}
		names := map[string]bool{}
		for _, n := range wf.Nodes {
			if names[n.Name] {
				t.Errorf("%s duplicate node name %q", f, n.Name)
			}
			names[n.Name] = true
		}
		for src, conns := range wf.Connections {
			if !names[src] {
				t.Errorf("%s connection source %q not in nodes", f, src)
			}
			for _, branch := range conns.Main {
				for _, edge := range branch {
					if !names[edge.Node] {
						t.Errorf("%s connection target %q not in nodes", f, edge.Node)
					}
				}
			}
		}
	}

	// 3. Dify OpenAPI 3.0.3 request schemas match api/dto.go field names and forbid unknown fields.
	oasRaw, err := os.ReadFile("examples/integrations/dify/magpie-dify-openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var oas struct {
		OpenAPI    string `yaml:"openapi"`
		Components struct {
			SecuritySchemes map[string]struct {
				Type   string `yaml:"type"`
				Scheme string `yaml:"scheme"`
			} `yaml:"securitySchemes"`
			Schemas map[string]struct {
				AdditionalProperties *bool          `yaml:"additionalProperties"`
				Properties           map[string]any `yaml:"properties"`
			} `yaml:"schemas"`
		} `yaml:"components"`
		Paths map[string]map[string]struct {
			OperationID string             `yaml:"operationId"`
			Security    []map[string][]any `yaml:"security"`
		} `yaml:"paths"`
	}
	if err := yaml.Unmarshal(oasRaw, &oas); err != nil {
		t.Fatalf("magpie-dify-openapi.yaml invalid YAML: %v", err)
	}
	if oas.OpenAPI != "3.0.3" {
		t.Errorf("openapi = %q, want 3.0.3", oas.OpenAPI)
	}
	if bs := oas.Components.SecuritySchemes["BearerAuth"]; bs.Type != "http" || bs.Scheme != "bearer" {
		t.Errorf("BearerAuth = %+v, want http/bearer", bs)
	}
	seenOp := map[string]bool{}
	for path, methods := range oas.Paths {
		for m, op := range methods {
			if op.OperationID == "" || seenOp[op.OperationID] {
				t.Errorf("%s %s duplicate/empty operationId %q", m, path, op.OperationID)
			}
			seenOp[op.OperationID] = true
			if len(op.Security) == 0 {
				t.Errorf("%s %s missing BearerAuth security", m, path)
			}
		}
	}

	dtoBySchema := map[string]reflect.Type{
		"ScrapeRequest": reflect.TypeOf(api.ScrapeRequest{}),
		"SearchRequest": reflect.TypeOf(api.SearchRequest{}),
		"MapRequest":    reflect.TypeOf(api.MapRequest{}),
		"ProbeRequest":  reflect.TypeOf(api.ProbeRequest{}),
		"BrandRequest":  reflect.TypeOf(api.BrandRequest{}),
	}
	for sName, rt := range dtoBySchema {
		sc, ok := oas.Components.Schemas[sName]
		if !ok {
			t.Errorf("Dify OpenAPI missing schema %s", sName)
			continue
		}
		if sc.AdditionalProperties == nil || *sc.AdditionalProperties {
			t.Errorf("Dify OpenAPI %s must set additionalProperties: false", sName)
		}
		validFields := map[string]bool{}
		for i := range rt.NumField() {
			tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
			if tag != "" && tag != "-" {
				validFields[tag] = true
			}
		}
		for prop := range sc.Properties {
			if !validFields[prop] {
				t.Errorf("Dify OpenAPI %s property %q does not exist on api.%s", sName, prop, sName)
			}
		}
	}
}

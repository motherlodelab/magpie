package magpie_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/motherlodelab/magpie"
	"github.com/motherlodelab/magpie/extract"
)

type exampleExtractor struct{}

func (exampleExtractor) Name() string { return "example" }

func (exampleExtractor) Extract(_ context.Context, _ extract.ExtractInput) (extract.ExtractResult, error) {
	rec := map[string]any{"product": "Acme Widget", "price": 42.0}
	raw, err := json.Marshal(rec)
	if err != nil {
		return extract.ExtractResult{}, err
	}
	return extract.ExtractResult{
		Record:   rec,
		Raw:      raw,
		Provider: "example",
		Model:    "example-1",
		Attempts: 1,
	}, nil
}

func ExampleNew() {
	client, err := magpie.New(
		magpie.WithTempDB(),
		magpie.WithMaxCost(1.00),
	)
	if err != nil {
		panic(err)
	}
	defer func() { _ = client.Close() }() //nolint:errcheck // example teardown

	fmt.Println("ready")
	// Output:
	// ready
}

func ExampleClient_Scrape() {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Hello Magpie</title></head><body><article><h1>Hello Magpie</h1><p>Structured web extraction in pure Go with zero LLM calls by default and deterministic markdown cleaning.</p></article></body></html>`)) //nolint:errcheck // httptest local
	}))
	defer srv.Close()

	client, err := magpie.New(magpie.WithTempDB())
	if err != nil {
		panic(err)
	}
	defer func() { _ = client.Close() }() //nolint:errcheck // example teardown

	res, err := client.Scrape(context.Background(), srv.URL, magpie.WithRender("static"))
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Title)
	// Output:
	// Hello Magpie
}

func ExampleClient_Crawl() {
	mux := http.NewServeMux()
	mux.HandleFunc("/robots.txt", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("User-agent: *\nAllow: /\n")) //nolint:errcheck // httptest local
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.URL.Path == "/about" {
			_, _ = w.Write([]byte(`<!doctype html><html><head><title>About</title></head><body><article><h1>About</h1><p>Magpie crawls sites politely with robots.txt support, per-host rate limiting, and SQLite checkpoints.</p></article></body></html>`)) //nolint:errcheck // httptest local
			return
		}
		_, _ = w.Write([]byte(`<!doctype html><html><head><title>Home</title></head><body><article><h1>Home</h1><p>Welcome to the local test site. Visit <a href="/about">About</a> for project details and documentation.</p></article></body></html>`)) //nolint:errcheck // httptest local
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	client, err := magpie.New(magpie.WithTempDB())
	if err != nil {
		panic(err)
	}
	defer func() { _ = client.Close() }() //nolint:errcheck // example teardown

	res, err := client.Crawl(context.Background(), srv.URL+"/",
		magpie.WithMaxPages(5),
		magpie.WithMaxDepth(1),
		magpie.WithRate(100),
		magpie.WithNoSitemap(true),
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("pages=%d records=%d\n", res.PagesOK, res.Records)
	// Output:
	// pages=2 records=2
}

func ExampleClient_Extract() {
	sch, err := extract.ParseSchema([]byte(`{
		"type": "object",
		"properties": {"product": {"type": "string"}, "price": {"type": "number"}},
		"required": ["product", "price"]
	}`))
	if err != nil {
		panic(err)
	}

	client, err := magpie.New(
		magpie.WithTempDB(),
		magpie.WithExtractor(exampleExtractor{}),
	)
	if err != nil {
		panic(err)
	}
	defer func() { _ = client.Close() }() //nolint:errcheck // example teardown

	html := `<html><body><article><h1>Acme Widget</h1><p>Price: $42.00</p></article></body></html>`
	res, err := client.Extract(context.Background(), html, sch)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%s: $%.0f\n", res.Record["product"], res.Record["price"])
	// Output:
	// Acme Widget: $42
}

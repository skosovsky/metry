// Package main shows how a host can authorize a cache adapter without adding an operation.
package main

import (
	"context"
	"fmt"

	"go.opentelemetry.io/otel/trace"

	"github.com/skosovsky/metry"
	"github.com/skosovsky/metry/genai"
)

type lookup struct {
	found bool
	index string
}

func attachLookup(grant *genai.SpanEnricher, target trace.Span, result lookup) error {
	return grant.Apply(target, genai.SpanEnrichment{
		Cache: &genai.CacheObservation{Hit: result.found, Source: result.index},
	})
}

func main() {
	ctx := context.Background()
	p, err := metry.New(ctx, metry.WithServiceName("search"))
	if err != nil {
		panic(err)
	}
	defer func() { _ = p.Shutdown(ctx) }()
	owner, err := genai.NewTrackerFromProvider(p)
	if err != nil {
		panic(err)
	}
	_, span, grant, err := owner.StartHostSpan(ctx, "search", "lookup")
	if err != nil {
		panic(err)
	}
	defer span.End()
	// The host explicitly delegates this write and retains the span lifetime.
	if err = attachLookup(grant, span, lookup{found: true, index: "catalog"}); err != nil {
		fmt.Println("cache observation skipped")
	}
}

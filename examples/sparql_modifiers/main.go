// Command sparql_modifiers demos SPARQL solution modifiers (FILTER / ORDER BY
// / LIMIT) used directly through the embedded Go API — no MCP server involved.
package main

import (
	"fmt"
	"log"

	"github.com/dshmyz/gracedb/pkg/gracedb"
	"github.com/dshmyz/gracedb/pkg/rdf"
)

func main() {
	// In-memory DB — no MCP server needed.
	db, err := gracedb.Open("")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	s := db.RDF()

	// Seed a few people with name + reviewCount attributes.
	people := []struct{ name, count string }{
		{"Alice", "42"},
		{"Bob", "17"},
		{"Charlie", "99"},
		{"David", "8"},
	}
	for _, p := range people {
		uri := rdf.NewIRI("http://example.org/person/" + p.name)
		if err := s.UpsertTriple(&rdf.Triple{Subject: uri,
			Predicate: rdf.NewIRI("http://schema.org/name"), Object: rdf.NewLiteral(p.name)}); err != nil {
			log.Fatal(err)
		}
		if err := s.UpsertTriple(&rdf.Triple{Subject: uri,
			Predicate: rdf.NewIRI("http://schema.org/reviewCount"), Object: rdf.NewLiteral(p.count)}); err != nil {
			log.Fatal(err)
		}
	}

	// 1. ORDER BY DESC + LIMIT — top review counts, no Go-side post-processing.
	rows, err := s.SPARQLSelect(`SELECT ?name ?count WHERE {
		?p <http://schema.org/name> ?name .
		?p <http://schema.org/reviewCount> ?count
	} ORDER BY DESC(?count) LIMIT 2`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("== top 2 by review count ==")
	for _, r := range rows {
		fmt.Printf("  %s: %s\n", r["?name"].Value, r["?count"].Value)
	}

	// 2. FILTER — names with reviewCount >= 20, sorted ascending.
	rows, err = s.SPARQLSelect(`SELECT ?name ?count WHERE {
		?p <http://schema.org/name> ?name .
		?p <http://schema.org/reviewCount> ?count
		FILTER(?count >= 20)
	} ORDER BY ?count`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("== reviewCount >= 20 (asc) ==")
	for _, r := range rows {
		fmt.Printf("  %s: %s\n", r["?name"].Value, r["?count"].Value)
	}

	// 3. String FILTER — names >= "B" (dictionary order).
	rows, err = s.SPARQLSelect(`SELECT ?name WHERE {
		?p <http://schema.org/name> ?name
		FILTER(?name >= "B")
	}`)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("== names >= \"B\" ==")
	for _, r := range rows {
		fmt.Printf("  %s\n", r["?name"].Value)
	}
}

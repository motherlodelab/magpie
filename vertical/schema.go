package vertical

// JSON Schema (draft 2020-12) for every registered extractor's record: the
// formal contract behind `magpie schema <vertical>`, the MCP
// get_vertical_schema tool, and the --schema a user customises a vertical
// with. Every property type is read off what its extractor emits (str →
// string, num → number, nameList/[]string → array of strings, nested maps
// → closed objects) — nothing is guessed. required stays empty on purpose:
// verticals omit a key they cannot find rather than emit null or a guess
// (the extractors say so in their comments). additionalProperties is false,
// so the contract is real: a newly emitted key fails
// TestVerticalSchema_Contract until it is reviewed into the schema and its
// golden under testdata/vertical/schema/.

// SchemaDialect is the JSON Schema dialect every vertical schema declares.
const SchemaDialect = "https://json-schema.org/draft/2020-12/schema"

// Schema returns the JSON Schema (draft 2020-12) describing the records
// vertical name emits, or false for an unknown name. The map is shared
// between calls: treat it as read-only.
func Schema(name string) (map[string]any, bool) {
	sch, ok := schemas[name]
	return sch, ok
}

// Type shorthands. Each call returns a fresh map, so entries never share
// sub-objects with each other.

func tString() map[string]any  { return map[string]any{"type": "string"} }
func tNumber() map[string]any  { return map[string]any{"type": "number"} }
func tBool() map[string]any    { return map[string]any{"type": "boolean"} }
func tStrings() map[string]any { return map[string]any{"type": "array", "items": tString()} }

func tArrayOf(items map[string]any) map[string]any {
	return map[string]any{"type": "array", "items": items}
}

// tObject is a closed object: exactly the named properties, no others.
// required lists the ones the extractor emits unconditionally.
func tObject(props map[string]any, required ...string) map[string]any {
	if required == nil {
		required = []string{}
	}
	return map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}
}

// verticalSchema wraps a property set in the document shape every
// vertical schema shares.
func verticalSchema(title string, props map[string]any) map[string]any {
	doc := tObject(props)
	doc["$schema"], doc["title"] = SchemaDialect, title
	return doc
}

// money is a parsed price — {amount, currency} from parsePriceString /
// offersPrice; currency is omitted when the symbol or priceCurrency is
// unknown, amount is always there.
var money = tObject(map[string]any{"amount": tNumber(), "currency": tString()}, "amount")

// flatAddressSchema is a schema.org PostalAddress flattened by flatAddressSchema;
// every part is optional (omission over guessing).
var flatAddressSchema = tObject(map[string]any{
	"street": tString(), "locality": tString(), "region": tString(),
	"postalCode": tString(), "country": tString(),
})

// priceOrString is a JSON-LD offers.price passed through raw: a number or
// the string spelling schema.org also permits.
var priceOrString = map[string]any{"type": []string{"number", "string"}}

// redditComment is one node of the permalink comment tree; replies
// recurses into the same shape through the document's $defs.entry.
var redditComment = tObject(map[string]any{
	"author": tString(), "score": tNumber(), "body": tString(), "created": tNumber(),
	"replies": tArrayOf(map[string]any{"$ref": "#/$defs/comment"}),
}, "author", "score", "body", "created", "replies")

// schemas is one entry per registered extractor, keyed by Info.Name and
// titled with Info.Label (TestVerticalSchema_Shape pins the pairing).
var schemas = map[string]map[string]any{
	"pypi": verticalSchema("PyPI", map[string]any{
		"name": tString(), "version": tString(), "summary": tString(),
		"author": tString(), "requires_python": tString(), "url": tString(),
	}),
	"npm": verticalSchema("npm", map[string]any{
		"name": tString(), "version": tString(), "description": tString(),
		"latest": tString(), "url": tString(),
	}),
	"crates_io": verticalSchema("crates.io", map[string]any{
		"name": tString(), "newest_version": tString(), "description": tString(),
		"downloads": tNumber(), "url": tString(),
	}),
	"dockerhub": verticalSchema("Docker Hub", map[string]any{
		"name": tString(), "description": tString(), "star_count": tNumber(),
		"pull_count": tNumber(), "last_updated": tString(),
	}),
	"huggingface": verticalSchema("Hugging Face", map[string]any{
		"kind": tString(), "id": tString(), "likes": tNumber(), "downloads": tNumber(),
		"tags": tStrings(), "pipeline_tag": tString(),
	}),
	// Three record shapes share one schema (repo / issue-or-PR / release).
	"github_repo": verticalSchema("GitHub", map[string]any{
		"kind": tString(), "full_name": tString(), "description": tString(),
		"stars": tNumber(), "forks": tNumber(), "language": tString(), "license": tString(),
		"open_issues": tNumber(), "title": tString(), "author": tString(),
		"state": tString(), "comments": tNumber(), "body": tString(),
		"tag": tString(), "url": tString(),
	}),
	"arxiv": verticalSchema("arXiv", map[string]any{
		"title": tString(), "authors": tStrings(), "summary": tString(),
		"published": tString(), "url": tString(),
	}),
	"stackoverflow": verticalSchema("Stack Overflow", map[string]any{
		"kind": tString(), "title": tString(), "score": tNumber(), "tags": tStrings(),
		"body": tString(), "owner": tString(),
		"answers": tArrayOf(tObject(map[string]any{
			"score": tNumber(), "body": tString(), "is_accepted": tBool(),
		}, "score", "body", "is_accepted")),
	}),
	// comments is a count on the HTML paths and the comment tree on the
	// .json permalink path.
	"reddit": func() map[string]any {
		sch := verticalSchema("Reddit", map[string]any{
			"kind": tString(), "url": tString(), "author": tString(),
			"comments": map[string]any{"anyOf": []any{
				tNumber(),
				tArrayOf(map[string]any{"$ref": "#/$defs/comment"}),
			}},
			"title": tString(), "selftext": tString(), "score": tNumber(),
		})
		sch["$defs"] = map[string]any{"comment": redditComment}
		return sch
	}(),
	"hackernews": verticalSchema("Hacker News", map[string]any{
		"kind": tString(), "title": tString(), "url": tString(), "points": tNumber(),
		"author": tString(), "comments": tNumber(), "text": tString(),
		"parent_id": tNumber(),
	}),
	"shopify_product": verticalSchema("Shopify product", map[string]any{
		"title": tString(), "vendor": tString(), "price": tNumber(), "type": tString(),
		"images": tStrings(), "url": tString(),
	}),
	// price is offers.price verbatim (number, the string spelling, or null
	// when the block carries no offers).
	"ecommerce_product": verticalSchema("E-commerce product", map[string]any{
		"name": tString(), "brand": tString(),
		"price":    map[string]any{"type": []string{"number", "string", "null"}},
		"currency": tString(), "availability": tString(), "url": tString(),
	}),
	"amazon_product": verticalSchema("Amazon product", map[string]any{
		"asin": tString(), "url": tString(), "title": tString(),
		"price": money, "list_price": money, "rating": tNumber(), "reviews": tNumber(),
		"availability": tString(), "features": tStrings(),
	}),
	"ebay_item": verticalSchema("eBay item", map[string]any{
		"item_id": tString(), "url": tString(), "title": tString(), "price": money,
		"condition": tString(), "seller": tString(), "availability": tString(),
	}),
	"etsy_listing": verticalSchema("Etsy listing", map[string]any{
		"listing_id": tString(), "url": tString(), "title": tString(), "price": money,
		"seller": tString(), "availability": tString(), "rating": tNumber(),
		"reviews": tNumber(),
	}),
	"woocommerce_product": verticalSchema("WooCommerce product", map[string]any{
		"url": tString(), "title": tString(), "price": money, "sku": tString(),
		"brand": tString(), "stock_status": tString(), "rating": tNumber(),
		"reviews": tNumber(), "images": tStrings(),
	}),
	"event": verticalSchema("Event", map[string]any{
		"url": tString(), "name": tString(), "startDate": tString(), "endDate": tString(),
		"isOnline": tBool(),
		"location": tObject(map[string]any{"name": tString(), "address": flatAddressSchema}),
		"offers": tArrayOf(tObject(map[string]any{
			"price": priceOrString, "currency": tString(),
			"availability": tString(), "url": tString(),
		})),
		"performers": tStrings(), "organizer": tString(),
	}),
	"og": verticalSchema("Open Graph", map[string]any{
		"og_title": tString(), "og_description": tString(), "og_image": tString(),
		"og_url": tString(), "og_type": tString(),
		"twitter_card": tString(), "twitter_title": tString(),
		"twitter_description": tString(), "twitter_image": tString(),
		"title": tString(), "description": tString(), "canonical": tString(),
		"h1": tString(),
	}),
	"article": verticalSchema("Article", map[string]any{
		"url": tString(), "headline": tString(), "authors": tStrings(),
		"datePublished": tString(), "dateModified": tString(),
		"publisher": tString(), "image": tString(),
	}),
	"local_business": verticalSchema("Local business", map[string]any{
		"url": tString(), "name": tString(), "telephone": tString(), "email": tString(),
		"address":      flatAddressSchema,
		"geo":          tObject(map[string]any{"lat": tNumber(), "lng": tNumber()}, "lat", "lng"),
		"openingHours": tStrings(), "priceRange": tString(), "sameAs": tStrings(),
	}),
	"job_posting": verticalSchema("Job posting", map[string]any{
		"url": tString(), "title": tString(), "organization": tString(),
		"remote": tBool(), "locations": tStrings(), "datePosted": tString(),
		"validThrough": tString(), "employmentType": tString(),
		"salary": tObject(map[string]any{
			"min": tNumber(), "max": tNumber(), "unit": tString(),
			"value": tNumber(), "currency": tString(),
		}),
		"description": tString(),
	}),
	"dev_to_article": verticalSchema("dev.to article", map[string]any{
		"url": tString(), "title": tString(), "author": tString(), "published": tString(),
		"tags": tStrings(), "reactions": tNumber(), "comments": tNumber(),
		"description": tString(),
	}),
	"rss": verticalSchema("RSS/Atom feed", map[string]any{
		"title": tString(), "link": tString(), "description": tString(),
		"items": tArrayOf(tObject(map[string]any{
			"title": tString(), "link": tString(), "published": tString(), "summary": tString(),
		})),
	}),
	"substack_post": verticalSchema("Substack post", map[string]any{
		"url": tString(), "title": tString(), "subtitle": tString(), "author": tString(),
		"published": tString(), "likes": tNumber(), "comments": tNumber(),
		"cover_image": tString(), "text": tString(),
	}),
	"trustpilot": verticalSchema("Trustpilot", map[string]any{
		"name": tString(), "rating_value": tNumber(), "review_count": tNumber(),
		"reviews": tArrayOf(tObject(map[string]any{
			"author": tString(), "rating": tNumber(), "date": tString(), "body": tString(),
		}, "author", "rating", "date", "body")),
	}),
	"upwork_job": verticalSchema("Upwork job", map[string]any{
		"url": tString(), "source": tString(), "title": tString(), "description": tString(),
		"budget": tString(), "category": tString(), "postedAt": tString(),
		"skills": tStrings(), "id": tString(),
	}),
	"youtube": verticalSchema("YouTube", map[string]any{
		"title": tString(), "author": tString(), "description": tString(),
		"views": tNumber(), "duration_s": tNumber(), "url": tString(),
	}),
	"wikipedia": verticalSchema("Wikipedia", map[string]any{
		"url": tString(), "lang": tString(), "title": tString(), "summary": tString(),
		"infobox":    map[string]any{"type": "object", "additionalProperties": tString()},
		"categories": tStrings(),
	}),
	"pubmed": verticalSchema("PubMed", map[string]any{
		"pmid": tString(), "title": tString(), "authors": tStrings(),
		"abstract": tString(), "journal": tString(), "published": tString(),
		"doi": tString(), "url": tString(),
	}),
	"dns": verticalSchema("DNS", map[string]any{
		"domain": tString(), "a": tStrings(), "aaaa": tStrings(), "cname": tString(),
		"mx": tArrayOf(tObject(map[string]any{
			"host": tString(), "pref": tNumber(),
		}, "host", "pref")),
		"ns": tStrings(), "txt": tStrings(),
		"has_spf": tBool(), "has_dmarc": tBool(),
	}),
	"rdap": verticalSchema("RDAP", map[string]any{
		"domain": tString(), "handle": tString(), "registrar": tString(),
		"status": tStrings(), "nameservers": tStrings(),
		"registered_at": tString(), "expires_at": tString(), "updated_at": tString(),
		"dnssec_signed": tBool(), "rdap_url": tString(),
	}),
	"ct_log": verticalSchema("CT Log", map[string]any{
		"domain": tString(), "cert_count": tNumber(),
		"subdomains": tStrings(), "issuers": tStrings(),
		"earliest_not_before": tString(), "latest_not_after": tString(),
		"certs": tArrayOf(tObject(map[string]any{
			"id": tNumber(), "common_name": tString(), "name_values": tStrings(),
			"issuer_name": tString(), "not_before": tString(), "not_after": tString(),
		}, "id", "common_name", "name_values", "issuer_name", "not_before", "not_after")),
	}),
	"fec": verticalSchema("FEC", map[string]any{
		"id": tString(), "name": tString(), "entity_type": tString(),
		"party": tString(), "office": tString(), "state": tString(),
		"cycles":              tArrayOf(tNumber()),
		"total_receipts":      tNumber(),
		"total_disbursements": tNumber(),
		"cash_on_hand":        tNumber(),
		"source_url":          tString(),
	}),
	"sec_filing": verticalSchema("SEC filing", map[string]any{
		"cik": tString(), "name": tString(), "entity_type": tString(),
		"sic": tString(), "sic_description": tString(), "fiscal_year_end": tString(),
		"tickers": tStrings(), "exchanges": tStrings(),
		"filings": tArrayOf(tObject(map[string]any{
			"form": tString(), "filing_date": tString(), "report_date": tString(),
			"accession_number": tString(), "primary_document": tString(), "document_url": tString(),
		}, "form")),
		"source_url": tString(),
	}),
	"sec_financials": verticalSchema("SEC financials", map[string]any{
		"cik": tString(), "entity_name": tString(),
		"metrics": tArrayOf(tObject(map[string]any{
			"metric": tString(), "concept": tString(), "label": tString(),
			"unit": tString(), "value": tNumber(), "start": tString(), "end": tString(),
			"filed": tString(), "form": tString(), "fy": tNumber(), "fp": tString(),
		}, "metric", "concept", "unit", "value")),
		"source_url": tString(),
	}),
	"real_estate": verticalSchema("Real estate", map[string]any{
		"url": tString(), "name": tString(), "description": tString(),
		"property_type": tString(), "price": money,
		"bedrooms": tNumber(), "bathrooms": tNumber(),
		"floor_size": tObject(map[string]any{"value": tNumber(), "unit": tString()}, "value"),
		"address":    flatAddressSchema,
		"geo":        tObject(map[string]any{"lat": tNumber(), "lng": tNumber()}, "lat", "lng"),
		"images":     tStrings(),
	}),
	"accommodation": verticalSchema("Accommodation", map[string]any{
		"url": tString(), "name": tString(), "description": tString(),
		"accommodation_type": tString(), "price_range": tString(),
		"star_rating":  tNumber(),
		"rating":       tObject(map[string]any{"value": tNumber(), "count": tNumber()}),
		"checkin_time": tString(), "checkout_time": tString(),
		"telephone": tString(), "amenities": tStrings(),
		"address": flatAddressSchema,
		"geo":     tObject(map[string]any{"lat": tNumber(), "lng": tNumber()}, "lat", "lng"),
		"images":  tStrings(),
	}),
	"reviews_jsonld": verticalSchema("Reviews (JSON-LD)", map[string]any{
		"url": tString(), "item_name": tString(), "item_type": tString(),
		"rating_value": tNumber(), "rating_count": tNumber(), "review_count": tNumber(),
		"best_rating": tNumber(), "worst_rating": tNumber(),
		"reviews": tArrayOf(tObject(map[string]any{
			"author": tString(), "rating": tNumber(), "date_published": tString(),
			"title": tString(), "body": tString(),
		})),
	}),
	"osm": verticalSchema("OpenStreetMap (Overpass)", map[string]any{
		"query": tString(), "count": tNumber(),
		"elements": tArrayOf(tObject(map[string]any{
			"id": tNumber(), "type": tString(), "lat": tNumber(), "lon": tNumber(),
			"name": tString(), "phone": tString(), "website": tString(),
			"address": tString(), "opening_hours": tString(),
			"tags": map[string]any{"type": "object", "additionalProperties": tString()},
		}, "id", "type")),
		"source_url": tString(),
	}),
	"nominatim_geocode": verticalSchema("Nominatim geocode", map[string]any{
		"query": tString(),
		"results": tArrayOf(tObject(map[string]any{
			"place_id": tNumber(), "osm_type": tString(), "osm_id": tNumber(),
			"name": tString(), "display_name": tString(), "category": tString(),
			"type": tString(), "lat": tNumber(), "lon": tNumber(),
			"address": map[string]any{"type": "object", "additionalProperties": tString()},
		})),
		"source_url": tString(),
	}),
	"census_demographics": verticalSchema("US Census demographics", map[string]any{
		"count": tNumber(),
		"records": tArrayOf(tObject(map[string]any{
			"name": tString(), "population": tNumber(), "median_income": tNumber(),
			"median_age": tNumber(), "state": tString(), "county": tString(), "tract": tString(),
		})),
		"source_url": tString(),
	}),
	"email_harvest": verticalSchema("Email harvest", map[string]any{
		"url": tString(), "domain": tString(), "emails": tStrings(),
		"domain_emails": tStrings(), "inferred_pattern": tString(),
		"sources": tArrayOf(tObject(map[string]any{
			"email": tString(), "source": tString(),
		}, "email", "source")),
	}),
	"email_verify_lite": verticalSchema("Email verify (lite)", map[string]any{
		"email": tString(), "local_part": tString(), "domain": tString(),
		"syntax_valid": tBool(), "has_mx": tBool(), "mx_hosts": tStrings(),
		"disposable": tBool(), "role_based": tBool(), "verdict": tString(),
	}),
	"tech_stack": verticalSchema("Tech stack", map[string]any{
		"url": tString(),
		"technologies": tArrayOf(tObject(map[string]any{
			"name": tString(), "category": tString(), "evidence": tString(),
		}, "name", "category", "evidence")),
		"categories": tStrings(), "server": tString(),
		"powered_by": tString(), "generator": tString(),
	}),
	"keyword_suggest": verticalSchema("Keyword suggest", map[string]any{
		"query": tString(), "provider": tString(), "suggestions": tStrings(),
		"count": tNumber(), "source_url": tString(),
	}),
}

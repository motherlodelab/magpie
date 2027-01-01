package vertical

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

func init() {
	register(Extractor{
		Info: Info{
			Name:     "real_estate",
			Label:    "Real estate",
			Desc:     "Property listing from schema.org RealEstateListing / SingleFamilyResidence / Apartment / Residence JSON-LD on agency sites (zero-LLM, explicit-only)",
			Patterns: []string{"https://{agency-site}/listings/{slug}"},
		},
		Match:   matchHTTP,
		Extract: extractRealEstate,
		OptIn:   true,
	})
	register(Extractor{
		Info: Info{
			Name:     "accommodation",
			Label:    "Accommodation",
			Desc:     "Hotel or lodging record from schema.org Accommodation / Hotel / LodgingBusiness JSON-LD (zero-LLM, explicit-only)",
			Patterns: []string{"https://{hotel-site}/rooms/{slug}"},
		},
		Match:   matchHTTP,
		Extract: extractAccommodation,
		OptIn:   true,
	})
	register(Extractor{
		Info: Info{
			Name:     "reviews_jsonld",
			Label:    "Reviews (JSON-LD)",
			Desc:     "Generic schema.org AggregateRating and Review[] harvest from any page's JSON-LD (zero-LLM, explicit-only)",
			Patterns: []string{"https://{site}/products/{slug}"},
		},
		Match:   matchHTTP,
		Extract: extractReviewsJSONLD,
		OptIn:   true,
	})
}

var realEstateTypes = []string{
	"RealEstateListing", "SingleFamilyResidence", "Apartment",
	"House", "Residence", "Condominium",
}

func extractRealEstate(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	m, ok := firstTypedBlock(body, realEstateTypes...)
	if !ok {
		return nil, fmt.Errorf("vertical: real_estate: no RealEstate/Residence JSON-LD at %s", u.String())
	}
	rec := map[string]any{"url": u.String()}
	if v := str(m, "name"); v != "" {
		rec["name"] = v
	}
	if v := str(m, "description"); v != "" {
		rec["description"] = v
	}
	if pt := firstTypeString(m["@type"]); pt != "" {
		rec["property_type"] = pt
	}
	if offers := child(m, "offers"); offers != nil {
		if p := num(offers, "price"); p > 0 {
			priceObj := map[string]any{"amount": p}
			if cur := str(offers, "priceCurrency"); cur != "" {
				priceObj["currency"] = cur
			}
			rec["price"] = priceObj
		}
	} else if p := num(m, "price"); p > 0 {
		priceObj := map[string]any{"amount": p}
		if cur := str(m, "priceCurrency"); cur != "" {
			priceObj["currency"] = cur
		}
		rec["price"] = priceObj
	}
	if b := num(m, "numberOfBedrooms", "numberOfRooms"); b > 0 {
		rec["bedrooms"] = b
	}
	if b := num(m, "numberOfBathroomsTotal", "numberOfFullBathrooms"); b > 0 {
		rec["bathrooms"] = b
	}
	if fs := child(m, "floorSize"); fs != nil {
		if val := num(fs, "value"); val > 0 {
			fso := map[string]any{"value": val}
			if unit := str(fs, "unitCode", "unitText"); unit != "" {
				fso["unit"] = unit
			}
			rec["floor_size"] = fso
		}
	}
	if addr := child(m, "address"); addr != nil {
		if fa := flatAddress(addr); len(fa) > 0 {
			rec["address"] = fa
		}
	}
	if geo := child(m, "geo"); geo != nil {
		lat, lng := num(geo, "latitude"), num(geo, "longitude")
		if lat != 0 || lng != 0 {
			rec["geo"] = map[string]any{"lat": lat, "lng": lng}
		}
	}
	if imgs := jsonLDImages(m["image"]); len(imgs) > 0 {
		rec["images"] = imgs
	}
	return rec, nil
}

var accommodationTypes = []string{
	"Hotel", "LodgingBusiness", "Resort", "BedAndBreakfast",
	"Hostel", "Motel", "VacationRental", "Accommodation",
}

func extractAccommodation(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	m, ok := firstTypedBlock(body, accommodationTypes...)
	if !ok {
		return nil, fmt.Errorf("vertical: accommodation: no Accommodation/Hotel JSON-LD at %s", u.String())
	}
	rec := map[string]any{"url": u.String()}
	if v := str(m, "name"); v != "" {
		rec["name"] = v
	}
	if v := str(m, "description"); v != "" {
		rec["description"] = v
	}
	if at := firstTypeString(m["@type"]); at != "" {
		rec["accommodation_type"] = at
	}
	if v := str(m, "priceRange"); v != "" {
		rec["price_range"] = v
	}
	if sr := child(m, "starRating"); sr != nil {
		if rv := num(sr, "ratingValue"); rv > 0 {
			rec["star_rating"] = rv
		}
	} else if rv := num(m, "starRating"); rv > 0 {
		rec["star_rating"] = rv
	}
	if ar := child(m, "aggregateRating"); ar != nil {
		rating := map[string]any{}
		if rv := num(ar, "ratingValue"); rv > 0 {
			rating["value"] = rv
		}
		if rc := int(num(ar, "reviewCount", "ratingCount")); rc > 0 {
			rating["count"] = rc
		}
		if len(rating) > 0 {
			rec["rating"] = rating
		}
	}
	if v := str(m, "checkinTime"); v != "" {
		rec["checkin_time"] = v
	}
	if v := str(m, "checkoutTime"); v != "" {
		rec["checkout_time"] = v
	}
	if v := str(m, "telephone"); v != "" {
		rec["telephone"] = v
	}
	if amenities := nameList(m["amenityFeature"]); len(amenities) > 0 {
		rec["amenities"] = amenities
	}
	if addr := child(m, "address"); addr != nil {
		if fa := flatAddress(addr); len(fa) > 0 {
			rec["address"] = fa
		}
	}
	if geo := child(m, "geo"); geo != nil {
		lat, lng := num(geo, "latitude"), num(geo, "longitude")
		if lat != 0 || lng != 0 {
			rec["geo"] = map[string]any{"lat": lat, "lng": lng}
		}
	}
	if imgs := jsonLDImages(m["image"]); len(imgs) > 0 {
		rec["images"] = imgs
	}
	return rec, nil
}

func extractReviewsJSONLD(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	body, err := fetchBytes(ctx, f, u.String())
	if err != nil {
		return nil, err
	}
	blocks := blocksOfTypes(body, "aggregateRating", "review", "Review")
	var host map[string]any
	var standaloneReviews []any
	for _, raw := range blocks {
		var m map[string]any
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		if m["aggregateRating"] != nil || m["review"] != nil {
			host = m
			break
		}
		if typedAny(m["@type"], []string{"Review"}) {
			standaloneReviews = append(standaloneReviews, m)
		}
	}
	if host == nil && len(standaloneReviews) == 0 {
		return nil, fmt.Errorf("vertical: reviews_jsonld: no AggregateRating or Review JSON-LD at %s", u.String())
	}

	rec := map[string]any{"url": u.String()}
	var rawReviews []any
	if host != nil {
		if v := str(host, "name"); v != "" {
			rec["item_name"] = v
		}
		if t := firstTypeString(host["@type"]); t != "" {
			rec["item_type"] = t
		}
		if ar := child(host, "aggregateRating"); ar != nil {
			if v := num(ar, "ratingValue"); v > 0 {
				rec["rating_value"] = v
			}
			if v := int(num(ar, "ratingCount")); v > 0 {
				rec["rating_count"] = v
			}
			if v := int(num(ar, "reviewCount")); v > 0 {
				rec["review_count"] = v
			}
			if v := num(ar, "bestRating"); v > 0 {
				rec["best_rating"] = v
			}
			if v := num(ar, "worstRating"); v > 0 {
				rec["worst_rating"] = v
			}
		}
		rawReviews = blockArray(host["review"])
	} else {
		rawReviews = standaloneReviews
	}

	var reviews []map[string]any
	for _, item := range rawReviews {
		rm := anyMap(item)
		if rm == nil {
			continue
		}
		row := map[string]any{}
		if author := str(rm, "author"); author != "" {
			row["author"] = author
		} else if am := child(rm, "author"); am != nil {
			if n := str(am, "name"); n != "" {
				row["author"] = n
			}
		}
		if rr := child(rm, "reviewRating"); rr != nil {
			if rv := num(rr, "ratingValue"); rv > 0 {
				row["rating"] = rv
			}
		}
		if d := str(rm, "datePublished"); d != "" {
			row["date_published"] = d
		}
		if title := str(rm, "name", "headline"); title != "" {
			row["title"] = title
		}
		if b := str(rm, "reviewBody", "description"); b != "" {
			row["body"] = b
		}
		if len(row) > 0 {
			reviews = append(reviews, row)
		}
	}
	rec["reviews"] = nonNilMaps(reviews)
	return rec, nil
}

func firstTypeString(v any) string {
	switch t := v.(type) {
	case string:
		return strings.TrimSpace(t)
	case []any:
		for _, e := range t {
			if s, ok := e.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

func jsonLDImages(v any) []string {
	var out []string
	add := func(e any) {
		switch ev := e.(type) {
		case string:
			if s := strings.TrimSpace(ev); s != "" {
				out = append(out, s)
			}
		case map[string]any:
			if u := str(ev, "url", "contentUrl"); u != "" {
				out = append(out, u)
			}
		}
	}
	if arr, ok := v.([]any); ok {
		for _, e := range arr {
			add(e)
		}
		return out
	}
	add(v)
	return out
}

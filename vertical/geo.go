package vertical

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"strconv"
	"strings"
)

const defaultGeoUserAgent = "magpie/0.8 (+https://magpiescraper.com)"

var (
	overpassBaseURL  = "https://overpass-api.de/api/interpreter"
	nominatimBaseURL = "https://nominatim.openstreetmap.org"
	censusBaseURL    = "https://api.census.gov/data"
)

func geoHeaders() []string {
	ua := strings.TrimSpace(os.Getenv("MAGPIE_GEO_UA"))
	if ua == "" {
		ua = defaultGeoUserAgent
	}
	return []string{
		"User-Agent: " + ua,
		"Accept: application/json",
	}
}

func init() {
	register(Extractor{
		Info: Info{
			Name:     "osm",
			Label:    "OpenStreetMap (Overpass)",
			Desc:     "Local businesses and POIs via OpenStreetMap Overpass API (zero-key, UA-required; e.g. leisure=fitness_centre)",
			Patterns: []string{"osm://leisure=fitness_centre?bbox=37.77,-122.43,37.79,-122.40", "https://overpass-api.de/api/interpreter?data=..."},
		},
		Match:   matchOSM,
		Extract: extractOSM,
	})
	register(Extractor{
		Info: Info{
			Name:     "nominatim_geocode",
			Label:    "Nominatim geocode",
			Desc:     "Forward and reverse geocoding via OpenStreetMap Nominatim (zero-key, UA-required)",
			Patterns: []string{"nominatim://1600+Amphitheatre+Parkway+Mountain+View", "https://nominatim.openstreetmap.org/search?q=Berlin&format=jsonv2"},
		},
		NormalizeInput: normalizeNominatimInput,
		Match:          matchNominatim,
		Extract:        extractNominatim,
	})
	register(Extractor{
		Info: Info{
			Name:     "census_demographics",
			Label:    "US Census demographics",
			Desc:     "US Census ACS5 population, median household income, and median age by geography (BYOK: requires MAGPIE_CENSUS_API_KEY)",
			Patterns: []string{"census://acs5/2023?for=county:075&in=state:06", "https://api.census.gov/data/2023/acs/acs5?get=NAME,B01003_001E&for=county:075&in=state:06"},
		},
		OptIn:   true,
		Match:   matchCensus,
		Extract: extractCensus,
	})
}

func matchOSM(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "osm" {
		return strings.Contains(u.Host, "=") && u.Query().Get("bbox") != ""
	}
	return matchHTTP(u) && hostIs(u, "overpass-api.de") && strings.HasPrefix(u.Path, "/api/interpreter")
}

func extractOSM(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	var query string
	var endpoint string
	if u.Scheme == "osm" {
		k, v, ok := strings.Cut(u.Host, "=")
		if !ok || strings.TrimSpace(k) == "" || strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("vertical: osm: host must be key=value (e.g. leisure=fitness_centre)")
		}
		bbox := strings.TrimSpace(u.Query().Get("bbox"))
		parts := strings.Split(bbox, ",")
		if len(parts) != 4 {
			return nil, fmt.Errorf("vertical: osm: bbox must be south,west,north,east")
		}
		coords := make([]float64, 4)
		for i, p := range parts {
			v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return nil, fmt.Errorf("vertical: osm: invalid bbox coordinate %q", p)
			}
			coords[i] = v
		}
		south, west, north, east := coords[0], coords[1], coords[2], coords[3]
		if south < -90 || south > 90 || north < -90 || north > 90 || south >= north {
			return nil, fmt.Errorf("vertical: osm: bbox latitude out of range (south < north within -90..90)")
		}
		if west < -180 || west > 180 || east < -180 || east > 180 || west >= east {
			return nil, fmt.Errorf("vertical: osm: bbox longitude out of range (west < east within -180..180)")
		}
		bbox = fmt.Sprintf("%g,%g,%g,%g", south, west, north, east)
		limit := 50
		if rawLim := u.Query().Get("limit"); rawLim != "" {
			if n, err := strconv.Atoi(rawLim); err == nil && n > 0 && n <= 500 {
				limit = n
			}
		}
		kSafe := strings.ReplaceAll(strings.TrimSpace(k), `"`, "")
		vSafe := strings.ReplaceAll(strings.TrimSpace(v), `"`, "")
		query = fmt.Sprintf(`[out:json][timeout:15];(node["%s"="%s"](%s);way["%s"="%s"](%s););out center %d;`,
			kSafe, vSafe, bbox, kSafe, vSafe, bbox, limit)
		endpoint = overpassBaseURL + "?data=" + url.QueryEscape(query)
	} else {
		query = u.Query().Get("data")
		endpoint = u.String()
	}

	raw, err := fetchJSON(ctx, f, endpoint, geoHeaders()...)
	if err != nil {
		return nil, err
	}
	rawEls, _ := raw["elements"].([]any)
	var elements []map[string]any
	for _, item := range rawEls {
		em := anyMap(item)
		if em == nil {
			continue
		}
		row := map[string]any{
			"id":   int64(num(em, "id")),
			"type": str(em, "type"),
		}
		lat, lon := num(em, "lat"), num(em, "lon")
		if lat == 0 && lon == 0 {
			if ctr := child(em, "center"); ctr != nil {
				lat, lon = num(ctr, "lat"), num(ctr, "lon")
			}
		}
		if lat != 0 || lon != 0 {
			row["lat"] = lat
			row["lon"] = lon
		}
		if tags := child(em, "tags"); tags != nil {
			if v := str(tags, "name"); v != "" {
				row["name"] = v
			}
			if v := str(tags, "phone", "contact:phone"); v != "" {
				row["phone"] = v
			}
			if v := str(tags, "website", "contact:website"); v != "" {
				row["website"] = v
			}
			if v := str(tags, "opening_hours"); v != "" {
				row["opening_hours"] = v
			}
			addrParts := []string{}
			for _, ak := range []string{"addr:housenumber", "addr:street", "addr:city", "addr:postcode"} {
				if av := str(tags, ak); av != "" {
					addrParts = append(addrParts, av)
				}
			}
			if len(addrParts) > 0 {
				row["address"] = strings.Join(addrParts, " ")
			}
			flatTags := map[string]any{}
			for tk, tv := range tags {
				if s, ok := tv.(string); ok {
					flatTags[tk] = s
				}
			}
			if len(flatTags) > 0 {
				row["tags"] = flatTags
			}
		}
		elements = append(elements, row)
	}
	return map[string]any{
		"query":      query,
		"count":      len(elements),
		"elements":   nonNilMaps(elements),
		"source_url": endpoint,
	}, nil
}

func normalizeNominatimInput(raw string) (string, bool) {
	s := strings.TrimSpace(raw)
	if s == "" || strings.Contains(s, "://") {
		return s, s != ""
	}
	return "nominatim://search?q=" + url.QueryEscape(s), true
}

func matchNominatim(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "nominatim" {
		return strings.TrimSpace(u.Query().Get("q")) != "" ||
			strings.TrimSpace(u.Host) != "" ||
			strings.Trim(u.Path, "/") != ""
	}
	return matchHTTP(u) && hostIs(u, "nominatim.openstreetmap.org") &&
		(strings.HasPrefix(u.Path, "/search") || strings.HasPrefix(u.Path, "/reverse"))
}

func extractNominatim(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	var query string
	var endpoint string
	if u.Scheme == "nominatim" {
		if q := strings.TrimSpace(u.Query().Get("q")); q != "" {
			query = q
		} else {
			raw := strings.TrimSpace(u.Host)
			if p := strings.Trim(u.Path, "/"); p != "" {
				if raw != "" {
					raw += " " + p
				} else {
					raw = p
				}
			}
			if unesc, err := url.PathUnescape(raw); err == nil {
				raw = unesc
			}
			query = strings.ReplaceAll(raw, "+", " ")
		}
		params := url.Values{
			"q":              {query},
			"format":         {"jsonv2"},
			"limit":          {"5"},
			"addressdetails": {"1"},
		}
		endpoint = nominatimBaseURL + "/search?" + params.Encode()
	} else {
		query = u.Query().Get("q")
		endpoint = u.String()
	}

	body, err := fetchBytes(ctx, f, endpoint, geoHeaders()...)
	if err != nil {
		return nil, err
	}
	var items []map[string]any
	if err := json.Unmarshal(body, &items); err != nil {
		var single map[string]any
		if err2 := json.Unmarshal(body, &single); err2 != nil {
			return nil, fmt.Errorf("vertical: nominatim_geocode: decode %s: %w", endpoint, err)
		}
		if len(single) > 0 {
			items = []map[string]any{single}
		}
	}
	var results []map[string]any
	for _, it := range items {
		row := map[string]any{}
		if v := int64(num(it, "place_id")); v > 0 {
			row["place_id"] = v
		}
		if v := str(it, "osm_type"); v != "" {
			row["osm_type"] = v
		}
		if v := int64(num(it, "osm_id")); v > 0 {
			row["osm_id"] = v
		}
		if v := str(it, "name"); v != "" {
			row["name"] = v
		}
		if v := str(it, "display_name"); v != "" {
			row["display_name"] = v
		}
		if v := str(it, "category"); v != "" {
			row["category"] = v
		}
		if v := str(it, "type"); v != "" {
			row["type"] = v
		}
		if lat, err := strconv.ParseFloat(str(it, "lat"), 64); err == nil {
			row["lat"] = lat
		}
		if lon, err := strconv.ParseFloat(str(it, "lon"), 64); err == nil {
			row["lon"] = lon
		}
		if addr := child(it, "address"); addr != nil {
			flat := map[string]any{}
			for k, v := range addr {
				if s, ok := v.(string); ok {
					flat[k] = s
				}
			}
			if len(flat) > 0 {
				row["address"] = flat
			}
		}
		if len(row) > 0 {
			results = append(results, row)
		}
	}
	return map[string]any{
		"query":      query,
		"results":    nonNilMaps(results),
		"source_url": endpoint,
	}, nil
}

func matchCensus(u *url.URL) bool {
	if u == nil {
		return false
	}
	if u.Scheme == "census" {
		return u.Query().Get("for") != ""
	}
	return matchHTTP(u) && hostIs(u, "api.census.gov") && strings.HasPrefix(u.Path, "/data/")
}

func extractCensus(ctx context.Context, f Fetcher, u *url.URL) (map[string]any, error) {
	apiKey := strings.TrimSpace(os.Getenv("MAGPIE_CENSUS_API_KEY"))
	if apiKey == "" {
		return nil, fmt.Errorf("%w: census_demographics requires MAGPIE_CENSUS_API_KEY (free key at https://api.census.gov/data/key_signup.html)", ErrMissingKey)
	}
	var endpoint string
	var cleanEndpoint string
	if u.Scheme == "census" {
		year := strings.Trim(u.Path, "/")
		if year == "" {
			year = "2023"
		}
		vars := u.Query().Get("get")
		if vars == "" {
			vars = "NAME,B01003_001E,B19013_001E,B01002_001E"
		}
		q := url.Values{"get": {vars}, "for": {u.Query().Get("for")}}
		if inParam := u.Query().Get("in"); inParam != "" {
			q.Set("in", inParam)
		}
		cleanEndpoint = fmt.Sprintf("%s/%s/acs/acs5?%s", censusBaseURL, year, q.Encode())
		q.Set("key", apiKey)
		endpoint = fmt.Sprintf("%s/%s/acs/acs5?%s", censusBaseURL, year, q.Encode())
	} else {
		parsed := *u
		q := parsed.Query()
		q.Del("key")
		parsed.RawQuery = q.Encode()
		cleanEndpoint = parsed.String()
		q.Set("key", apiKey)
		parsed.RawQuery = q.Encode()
		endpoint = parsed.String()
	}

	body, err := fetchBytes(ctx, f, endpoint, "Accept: application/json")
	if err != nil {
		return nil, err
	}
	var table [][]string
	if err := json.Unmarshal(body, &table); err != nil {
		return nil, fmt.Errorf("vertical: census_demographics: decode: %w", err)
	}
	if len(table) < 2 {
		return nil, fmt.Errorf("vertical: census_demographics: no rows returned")
	}
	headers := table[0]
	var records []map[string]any
	for _, rowVals := range table[1:] {
		row := map[string]any{}
		for i, h := range headers {
			if i >= len(rowVals) {
				continue
			}
			val := rowVals[i]
			switch h {
			case "NAME":
				row["name"] = val
			case "B01003_001E":
				if n, err := strconv.ParseFloat(val, 64); err == nil {
					row["population"] = n
				}
			case "B19013_001E":
				if n, err := strconv.ParseFloat(val, 64); err == nil {
					row["median_income"] = n
				}
			case "B01002_001E":
				if n, err := strconv.ParseFloat(val, 64); err == nil {
					row["median_age"] = n
				}
			case "state":
				row["state"] = val
			case "county":
				row["county"] = val
			case "tract":
				row["tract"] = val
			}
		}
		if len(row) > 0 {
			records = append(records, row)
		}
	}
	return map[string]any{
		"count":      len(records),
		"records":    nonNilMaps(records),
		"source_url": cleanEndpoint,
	}, nil
}

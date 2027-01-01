# Research report — scraping vertical demand (2026-12-28)

Produced by `magpie research` (deep effort), run `94df93e99d044b02-11291`,
132 verified facts, total spend $1.3743. First attempt died at the write step on a
provider timeout; resumed via the library API (`research.Job.RunID`) which
re-entered from the stored facts. Citations below are footnotes to snapshots
stored in the local cache.db. Header added by the operator session; the
"Field inventories" section at the end is a separate operator expansion
(verification method stated there), not part of the LLM run.

# Research Report: High-Demand Scraping Verticals 2025–2026 and Extractor Priorities

## Executive Summary

E-commerce/price monitoring shows the strongest evidenced demand (global sales projected at $7.5 trillion by 2030; price monitoring is the fastest-growing use case at an 18.05% CAGR), followed by finance (hedge-fund alternative-data spend approaching $10B by 2026, ~15% web-scraped) and the named emerging niches of social monitoring, job boards, and real estate [^1][^2][^3][^4]. Zero-key structured sources exist across most verticals: JSON-LD is on 41% of pages, schema.org offers dedicated types (JobPosting, Apartment, Accommodation, AggregateRating, AggregateOffer), and Rightmove publishes an official feed spec [^5][^6][^7][^8][^9][^10][^11]. Incumbent coverage is broad — Bright Data alone ships 1,400+ ready-made scrapers including a 163.8M-record Zillow price-history scraper — but per-site structured-output gaps persist, with Nimble offering JSON for only 6 of the 100 most visited domains [^12][^13][^14]. Events and reviews have no demand evidence in the fact set, and travel demand is contested. Recommended new extractors, in order: real_estate, accommodation (travel), finance/company, and generic reviews/AggregateRating.

## Comparison Table

| Vertical | Demand evidence | Zero-key structured sources | Incumbent coverage | Gap vs existing 27 |
|---|---|---|---|---|
| E-commerce/products | Strongest: [^1][^2] | AggregateOffer [^10] | Heaviest anti-bot [^15]; Bright Data catalog [^12] | Mostly covered (amazon, shopify, ebay, etsy, woocommerce, ecommerce_product) |
| Finance/company | High: [^3][^16] | BankAccount [^17] | Not specified per vertical | **Uncovered** |
| Real estate | Emerging niche [^4][^18] | Apartment [^7]; Rightmove feed [^11]; branchCode [^19] | Bright Data: 163.8M-record Zillow scraper [^13], dataset [^20], MCP/SKILL.md/CLI [^21] | **Uncovered** |
| Social | Emerging niche [^4][^22] | None cited | Bright Data 5/5 platforms [^23] | Partial (reddit only) |
| Job postings | Emerging niche [^4] | JobPosting, 100K–1M domains [^6][^24] | Apify Actor marketplace [^25] | Covered (job_posting, upwork) |
| Travel | Contested [^26] vs [^27] | Accommodation [^8][^28]; tourBookingPage [^29] | Not specified | **Uncovered** |
| Reviews | None cited | AggregateRating [^9] | Google tightened rules [^30] | Partial (trustpilot) |
| Events | None cited | None cited | None cited | Covered (event) |

## Conflicts

- **Travel demand:** Web scraping has revolutionized dynamic pricing and customer experience management in the travel sector [^26], but travel and tourism fall into the residual "others" segment rather than named high-demand verticals [^27].
- **Underserved hypothesis:** Bright Data alone ships more than 1,400 ready-made scrapers, weakening the underserved hypothesis [^12], yet a major provider offers dedicated JSON output for only 6 of the 100 most visited domains, suggesting per-site gaps remain [^14].
- **Real estate difficulty:** E-commerce carries the heaviest anti-bot, implying real estate faces comparatively lighter unblocking difficulty [^15], while real estate scraping involves CAPTCHAs and hidden JavaScript [^31], many sites prohibit scraping in ToS [^32], and scale requires rotating proxies [^33].
- **Benchmark reliability:** usestring benchmarked Apify 85.4%, Firecrawl 83.0%, Bright Data 66.2%, Oxylabs 48.4%, Scrapingdog 37.0% [^34][^35], but Bright Data, Oxylabs and Zyte have never been benchmarked by Scrapeway, so no comparable per-vertical success data exists there [^36]. Additionally, dedicated per-site endpoints would plausibly return pages the general path did not [^37].

## Key Findings

**Commercial coverage.** Firecrawl bundles crawl/map/extract at one credit per page and Search at 2 credits per 10 results, plus vertical indexes (Developer, Government, Research with ~43M abstracts) and Alexandria routing to official/licensed data sources [^38][^39][^40][^41][^42][^43]. Firecrawl's taxonomy lists ScrapingDog under SERP APIs [^44]; Scrapingdog succeeded on only 3.3% of PerimeterX-protected targets [^45]. Oxylabs is billed on bandwidth with no per-page figure [^46]. Only Bright Data among the five offers an MCP server for AI-agent access [^47][^21].

**Feasibility cautions.** Bot-protection adoption rose to 33% of desktop and 32% of mobile sites, raising baseline difficulty [^48]. LLM-based extraction costs up to 50x more than non-LLM approaches [^49]. Natural real-estate fields are address, price, square footage, bedrooms/bathrooms, and listing dates [^50].

**Prioritized new extractors:**
1. **real_estate** — emerging niche demand [^4]; Apartment type [^7]; lighter anti-bot than e-commerce [^15]; ToS/legal barrier [^32].
2. **accommodation (travel)** — mature vocabulary (Accommodation type, hotels guide) [^8][^28]; demand contested [^26][^27].
3. **finance/company** — large spend evidence [^3][^16]; zero-key schema thin (BankAccount only) [^17].
4. **reviews (AggregateRating)** — standard type exists [^9]; confirm rich-result eligibility first [^30].

**Not answered by these facts:** no demand metrics for events or reviews; no per-vertical JSON-LD adoption except JobPosting; no Apify/Bright Data/ScrapingDog/Oxylabs per-vertical pricing; no Oxylabs or ScrapingDog vertical product detail; no company-data JSON-LD sources beyond BankAccount; and ASPC, unlike Rightmove, publishes no official public API [^51].

## Sources

[^1]: https://scrapeops.io/web-scraping-playbook/web-scraping-market-report-2025/ — "With global e-commerce sales projected to reach **$7.5 trillion by 2030**, web scraping has become essential for tasks like price monitoring, inventory management, and competitor analysis." (checked 2026-12-28T10:57:43.489581767Z)
[^2]: https://www.mordorintelligence.com/industry-reports/web-scraping-market — "Price and competitive monitoring is the fastest-growing segment, with a projected CAGR of 18.05% during 2027-2032." (checked 2026-12-28T11:00:51.378638479Z)
[^3]: https://amazonscraperapi.com/reports/global-web-scraping-market-forecast — "Hedge fund alt-data spend approaching $10B by 2026; web-scraped data ~15% of total." (checked 2026-12-28T11:02:24.186936449Z)
[^4]: https://scrapeops.io/web-scraping-playbook/web-scraping-market-report-2025/ — "Additionally, there is growing demand for **specialized scraping tools** tailored to specific industries, such as social media monitoring, job board scraping, and real estate data extraction." (checked 2026-12-28T10:57:43.489581767Z)
[^5]: https://schemawriter.ai/technical-seo-statistics/ — "JSON-LD is used on 41% of pages as of 2024, up from 37% in 2022, making it the dominant implementation format for schema markup, ahead of Microdata and RDFa." (checked 2026-12-28T11:01:59.28829461Z)
[^6]: https://schema.org/JobPosting — "100K - 1M Domains Based on monthly aggregations from Google's web index." (checked 2026-12-28T10:57:42.572571614Z)
[^7]: https://schema.org/version/latest — "a self-contained housing unit (a type of residential real estate) that occupies only part of a building" (checked 2026-12-28T10:58:47.991244321Z)
[^8]: https://schema.org/version/latest — "An accommodation is a place that can accommodate human beings, e.g. a hotel room, a camping pitch, or a meeting room." (checked 2026-12-28T10:58:47.991244321Z)
[^9]: https://schema.org/version/latest — "The average rating based on multiple ratings or reviews." (checked 2026-12-28T10:58:47.991244321Z)
[^10]: https://schema.org/version/latest — "When a single product is associated with multiple offers (for example, the same pair of shoes is offered by different merchants), then AggregateOffer can be used." (checked 2026-12-28T10:58:47.991244321Z)
[^11]: https://arxiv.org/pdf/2607.06012 — "Rightmove:RealTimeDataFeed–APIWebServicesSpeciﬁcation,Version1.3.3,p.30(2018)" (checked 2026-12-28T10:57:42.51986034Z)
[^12]: https://aimultiple.com/web-scraping-apis — "More than 1,400 ready-made scrapers, each returning parsed JSON." (checked 2026-12-28T11:01:22.20768045Z)
[^13]: https://brightdata.com/products/web-scraper/real-estate — "URL, Zpid, Date, Event, Posting is rental, Price, Price change rate, Price per squarefoot, and more. 163.8M records" (checked 2026-12-28T11:04:18.685736615Z)
[^14]: https://aimultiple.com/web-scraping-apis — "Dedicated JSON coverage for 6 of the 100 most visited domains." (checked 2026-12-28T11:01:22.20768045Z)
[^15]: https://aimultiple.com/web-scraping-apis — "Because e-commerce domains carry the heaviest anti-bot protection, we benchmarked the web data scraping providers on the top 100 e commerce domains." (checked 2026-12-28T11:01:22.20768045Z)
[^16]: https://straitsresearch.com/report/web-scraper-software-market — "Contact scraping is employed by businesses in a variety of sectors, such as advertising, media, and financial services, to accumulate leads and construct their customer databases." (checked 2026-12-28T11:04:14.461109265Z)
[^17]: https://schema.org/version/latest — "A product or service offered by a bank whereby one may deposit, withdraw or transfer money and in some cases be paid interest." (checked 2026-12-28T10:58:47.991244321Z)
[^18]: https://scrapeops.io/web-scraping-playbook/web-scraping-market-report-2025/ — "Property markets worldwide rely on web scraping to unlock valuable insights into pricing trends, demand patterns, and investment opportunities." (checked 2026-12-28T10:57:43.489581767Z)
[^19]: https://schema.org/LocalBusiness — "A short textual code (also called "store code") that uniquely identifies a place of business." (checked 2026-12-28T11:00:37.813791557Z)
[^20]: https://brightdata.com/products/web-scraper/real-estate — "Just want data? Skip scraping. Purchase a Real Estate dataset" (checked 2026-12-28T11:04:18.685736615Z)
[^21]: https://brightdata.com/products/web-scraper/real-estate — "Yes. Connect any agent through the hosted MCP server, point a coding agent at brightdata.com/SKILL.md to set itself up, or use the CLI." (checked 2026-12-28T11:04:18.685736615Z)
[^22]: https://scrapeops.io/web-scraping-playbook/web-scraping-market-report-2025/ — "Through web scraping, agencies track social media trends, decode consumer behavior patterns, and craft data-driven campaigns that resonate with target audiences." (checked 2026-12-28T10:57:43.489581767Z)
[^23]: https://aimultiple.com/web-scraping-apis — "Added Bright Data's coverage of all 5 tested social platforms to benchmark highlights" (checked 2026-12-28T11:01:22.20768045Z)
[^24]: https://schema.org/JobPosting — "A listing that describes a job opening in a certain organization." (checked 2026-12-28T10:57:42.572571614Z)
[^25]: https://usestring.ai/comparisons/best-web-scraping-apis — "Apify's marketplace of prebuilt Actors covers many named sites." (checked 2026-12-28T10:57:42.855000795Z)
[^26]: https://scrapeops.io/web-scraping-playbook/web-scraping-market-report-2025/ — "The evolution of dynamic pricing and customer experience management in travel has been revolutionized by web scraping." (checked 2026-12-28T10:57:43.489581767Z)
[^27]: https://straitsresearch.com/report/web-scraper-software-market — "Research institutes, law firms, and travel and tourism enterprises comprise the other segment." (checked 2026-12-28T11:04:14.461109265Z)
[^28]: https://schema.org/version/latest — "dedicated document on the use of schema.org for marking up hotels and other forms of accommodations" (checked 2026-12-28T10:58:47.991244321Z)
[^29]: https://schema.org/LocalBusiness — "Accommodation or ApartmentComplex in a real estate setting" (checked 2026-12-28T11:00:37.813791557Z)
[^30]: https://www.axiolo.com/tools/schema-generator — "Google has tightened the rules around review snippets, so confirm eligibility in current Google documentation before deploying." (checked 2026-12-28T11:14:38.266284221Z)
[^31]: https://www.datahen.com/blog/scraping-real-estate-data-best-practices-and-legal-tips/ — "There are many challenges, like dealing with CAPTCHAs, hidden JavaScript, and keeping your data up to date." (checked 2026-12-28T10:59:55.369195656Z)
[^32]: https://www.datahen.com/blog/scraping-real-estate-data-best-practices-and-legal-tips/ — "Many sites prohibit scraping in their Terms of Service, and intellectual property rules may apply." (checked 2026-12-28T10:59:55.369195656Z)
[^33]: https://www.datahen.com/blog/scraping-real-estate-data-best-practices-and-legal-tips/ — "Incorporate rotating proxies to avoid IP bans, schedule tasks to spread load, and monitor error rates meticulously." (checked 2026-12-28T10:59:55.369195656Z)
[^34]: https://usestring.ai/comparisons/best-web-scraping-apis — "Apify 85.4%, Firecrawl 83.0%" (checked 2026-12-28T10:57:42.855000795Z)
[^35]: https://usestring.ai/comparisons/best-web-scraping-apis — "Bright Data 66.2%, Nimble 55.6%, Oxylabs 48.4%, ZenRows 37.6%, Scrapingdog 37.0%" (checked 2026-12-28T10:57:42.855000795Z)
[^36]: https://scrapfly.io/blog/posts/best-web-scraping-apis — "None of Bright Data, Oxylabs or Zyte have been benchmarked." (checked 2026-12-28T11:15:25.442095832Z)
[^37]: https://usestring.ai/comparisons/best-web-scraping-apis — "Several vendors also sell a dedicated endpoint for a specific site, and a dedicated endpoint would plausibly return a page the general path did not." (checked 2026-12-28T10:57:42.855000795Z)
[^38]: https://usestring.ai/comparisons/best-web-scraping-apis — "Firecrawl bundles crawl, map and extract, and charges one credit a page whatever the protection." (checked 2026-12-28T10:57:42.855000795Z)
[^39]: https://www.firecrawl.dev/blog/web-search-api — "Firecrawl Search costs 2 Firecrawl credits per 10 results." (checked 2026-12-28T10:59:45.851537715Z)
[^40]: https://www.firecrawl.dev/blog/web-search-api — "The Firecrawl Developer Index covers issues, merged pull requests, and READMEs from public code repositories, plus curated documentation sites." (checked 2026-12-28T10:59:45.851537715Z)
[^41]: https://www.firecrawl.dev/blog/web-search-api — "The Firecrawl Government Index covers US federal, state, and local statutes, regulations, codes, court opinions, and other government publications, and its searches use no Firecrawl credits." (checked 2026-12-28T10:59:45.851537715Z)
[^42]: https://www.firecrawl.dev/blog/web-search-api — "The Firecrawl Research Index covers roughly 43 million paper abstracts from PubMed, bioRxiv, medRxiv, and arXiv, and can read passages from inside a paper." (checked 2026-12-28T10:59:45.851537715Z)
[^43]: https://www.firecrawl.dev/blog/web-search-api — "Firecrawl Alexandria adds data providers to the same query: put `alexandria` in `sources` and the response lists tools from public APIs and licensed publishers next to the web results." (checked 2026-12-28T10:59:45.851537715Z)
[^44]: https://www.firecrawl.dev/blog/web-search-api — "| SERP API | Links, titles and short snippets from a search engine's results page | SerpAPI, Serper, ScrapingDog |" (checked 2026-12-28T10:59:45.851537715Z)
[^45]: https://usestring.ai/comparisons/best-web-scraping-apis — "3.3% against PerimeterX, the lowest of the seventeen" (checked 2026-12-28T10:57:42.855000795Z)
[^46]: https://usestring.ai/comparisons/best-web-scraping-apis — "Billed on bandwidth, so there is no per-page figure" (checked 2026-12-28T10:57:42.855000795Z)
[^47]: https://usestring.ai/comparisons/best-web-scraping-apis — "String, Scrapfly, ZenRows, ScrapingAnt, and Bright Data each offer an MCP server, per the vendor sections below." (checked 2026-12-28T10:57:42.855000795Z)
[^48]: https://www.zyte.com/learn/2025-industry-report-developers/ — "We observe another jump in adoption from 29% of desktop sites and 26% of mobile sites in 2022 to 33% and 32% respectively now." (checked 2026-12-28T10:58:52.205261403Z)
[^49]: https://www.zyte.com/learn/2025-industry-report-developers/ — "extraction with the LLM-approach costs up to 50x more than Zyte’s non-LLM approach." (checked 2026-12-28T10:58:52.205261403Z)
[^50]: https://www.datahen.com/blog/scraping-real-estate-data-best-practices-and-legal-tips/ — "Typical data fields are address, price, square footage, number of bedrooms/bathrooms, and listing dates." (checked 2026-12-28T10:59:55.369195656Z)
[^51]: https://arxiv.org/pdf/2607.06012 — "UnlikemajornationalplatformssuchasRightmove4orZoopla5,ASPCdoesnotpublishanoﬃcialpublicAPI." (checked 2026-12-28T10:57:42.51986034Z)

---

# Field inventories per vertical (operator expansion, 2026-12-28)

*Not part of the LLM research run above.* Every field list below was verified
against a live source the same day: the schema.org **30.1** release dump
(property lists extracted by `schema:domainIncludes`; hierarchy by
`rdfs:subClassOf`), live EDGAR calls on CIK 0000320193 (Apple), live
Nominatim/Overpass/Google-suggest/Platform calls, and DNS/header probes on
allbirds.com (Shopify) and ma.tt (WordPress). Shipped-vertical field maps were
read from `vertical/*.go`, not guessed. ⚠ marks the two probes that produced
corrections. Standing rule still applies: re-probe every source live before
building the extractor.

## A. Finance — `sec_filing` + `sec_financials` (Phase L, first)

### `sec_filing` — EDGAR submissions API

Source: `https://data.sec.gov/submissions/CIK{10-digit}.json` — no key,
**User-Agent required** (same contract as `crates_io`), SEC guideline max
10 req/s. Verified live on Apple (CIK 0000320193).

Record — envelope:

| Field | Example |
| :-- | :-- |
| `cik`, `entityType`, `ein`, `fiscalYearEnd` | 32019, "operating", …, "0930" |
| `name`, `tickers[]`, `exchanges[]` | "Apple Inc.", ["AAPL"], ["Nasdaq"] |
| `sic`, `sicDescription` | 3571, "Electronic Computers" |
| `stateOfIncorporation`, `lei`, `phone`, `website`, `description`, `category`, `flags` | … |
| `formerNames[]`, `addresses[]` | renames; HQ/registered addresses |
| `insiderTransactionForOwnerExists`, `insiderTransactionForIssuerExists` | bools |

Record — `filings.recent` (parallel arrays, 1000 rows; older years via
`filings.files[]` year-zipped JSONs):

| Field | What it is |
| :-- | :-- |
| `form` | 10-K, 10-Q, 8-K, S-1, 4, 13F, D, F-* |
| `filingDate`, `reportDate`, `acceptanceDateTime` | when filed / period |
| `accessionNumber` | `0001140361-26-049485` |
| `primaryDocument`, `primaryDocDescription` | doc path inside the archive |
| `act`, `fileNumber`, `filmNumber`, `core_type` | statutory metadata |
| `isXBRL`, `isInlineXBRL`, `isXBRLNumerical`, `size` | machine-readability |

Derivable: filing URL =
`https://www.sec.gov/Archives/edgar/data/{cik}/{accession w/o dashes}/{primaryDocument}`.
Feed for `watch`: filter by `form` + `filingDate` → "alert when my watchlist
files a 10-K".

### `sec_financials` — EDGAR XBRL companyfacts API

Source: `https://data.sec.gov/api/xbrl/companyfacts/CIK{10-digit}.json`
(or one concept: `/api/xbrl/companyconcept/CIK…/us-gaap/{Concept}.json`).
Verified live: Apple = 3.9 MB, `facts` = `dei` (2 concepts) + `ffd` +
`us-gaap` (**512 concepts**).

Record shape:

| Layer | Fields |
| :-- | :-- |
| envelope | `cik`, `entityName`, `facts{dei,ffd,us-gaap}` |
| per concept | `label`, `description`, `units{USD,shares,pure,…}[]` |
| per datum (verified: `{"start":"2006-10-01","end":"2007-09-29","val":3496000000,"accn":"…","fy":2009,"fp":"FY","form":"10-K","filed":"2009-10-27"}`) | `start`, `end`, `val`, `accn`, `fy`, `fp`, `form`, `filed`, `frame?` (dedup key like "CY2007") |

Concepts to surface in the default record (all verified present on Apple):
Revenues, Assets, StockholdersEquity, NetIncomeLoss,
EarningsPerShareDiluted, CashAndCashEquivalentsAtCarryingValue — plus
`dei`: EntityCommonStockSharesOutstanding, EntityPublicFloat. The record:
ticker → concept → period series (`{period, val, form, filed}`), as-filed.
One extractor = every US-listed company's financials, zero key.

## B. `real_estate` — JSON-LD harvest (roadmap #2)

Types and properties verified against the schema.org 30.1 dump:

- **`RealEstateListing`** (⊑ WebPage): `datePosted`, `leaseLength`
- **`Accommodation`** (⊑ Place): `numberOfRooms`, `numberOfBedrooms`,
  `numberOfBathroomsTotal`, `numberOfFullBathrooms`, `numberOfPartialBathrooms`,
  `occupancy`, `floorSize` (QuantitativeValue → sqft), `floorLevel`,
  `leaseLength`, `petsAllowed`, `amenityFeature[]`, `bed` (BedDetails),
  `accommodationFloorPlan` (FloorPlan), `tourBookingPage`
- **`Apartment`** ⊑ Accommodation, **`SingleFamilyResidence`** ⊑ House ⊑
  Accommodation, **`Residence`** ⊑ Place — type variants, same prop set
- Shared from Place/Thing: `name`, `description`, `url`, `image`/`photo`,
  `address` (PostalAddress: `streetAddress`, `addressLocality`,
  `addressRegion`, `postalCode`, `addressCountry`), `geo`/`latitude`/`longitude`,
  `telephone`, `email` (Organization/Person)
- Price via an attached **`Offer`**: `price`, `priceCurrency`,
  `availability`, `validFrom`/`validThrough`, `seller`, `category`

That covers the datahen "typical fields" [^50] exactly: address (PostalAddress),
price (Offer), square footage (floorSize), bedrooms/bathrooms
(numberOfBedrooms/numberOfBathroomsTotal), listing dates (datePosted /
validThrough). **Explicitly out of scope:** Zillow/Rightmove/ASPC —
CAPTCHA-walled and/or ToS-gray [^31][^32][^51]; the harvest target is the
thousands of independent agency sites that embed JSON-LD (the
`local_business`/`ecommerce_product` pattern, real-estate edition).

## C. `accommodation` — travel/hotels (roadmap #3, one phase with B)

- **`LodgingBusiness`** ⊑ LocalBusiness ⊑ (Organization, Place):
  own props `amenityFeature[]`, `audience`, `availableLanguage[]`,
  `checkinTime`, `checkoutTime`, `numberOfRooms`; inherited:
  `starRating` (domain: LodgingBusiness/FoodEstablishment),
  `priceRange`, `openingHours` (LocalBusiness), `telephone`, `email`
  (Organization), `address`, `geo`, `photo`, `name`, `description`,
  `aggregateRating`, `review[]`
- **Room blocks** (`Accommodation`/HotelRoom, often under a venue's
  `containsPlace`): `bed` (BedDetails: `numberOfBeds`, `typeOfBed`),
  `occupancy` (QuantitativeValue), `floorSize`, `numberOfRooms`,
  `amenityFeature[]`, `petsAllowed`
- Price/availability on booking pages via **`Offer`** (`price`,
  `priceCurrency`, `availability`, `validFrom`/`validThrough`)
- Canonical markup guide: schema.org hotels doc [^28]. Demand contested
  [^26][^27]; big OTAs hostile — target hotel/venue own sites and tour
  operators.

## D. `reviews_jsonld` — generic Review/AggregateRating (roadmap #4)

Verified property domains — these blocks hang off `Brand, CreativeWork,
Event, Offer, Organization, Place, Product, Service` (i.e. nearly every
vertical magpie already touches):

- **`Review`** ⊑ CreativeWork: `itemReviewed` (Thing @type+name),
  `reviewRating` (Rating: `ratingValue`, `bestRating`, `worstRating`),
  `reviewBody`, `author` (Person/Organization name), `datePublished`,
  `publisher`, `headline`
- **`AggregateRating`** ⊑ Rating: `itemReviewed`, `ratingValue`,
  `bestRating`, `worstRating`, `ratingCount`, `reviewCount`
- Record = trustpilot's shape generalized: `name`, `rating_value`,
  `review_count`, `reviews[] {author, rating, date, body}` — the shipped
  trustpilot vertical already builds exactly this; business.go already lifts
  `rating_value`/`review_count` from LocalBusiness pages
- Offer coupling: `Offer` itself carries `aggregateRating` + `review[]`
  (verified domain list) — so product pages yield reviews in the same pass
- Google's tightened rules [^30] are about *publisher* rich-result
  eligibility, not extraction; mark as softened adoption risk, not a blocker

## E. Phase M — `osm` + `census_demographics` + `nominatim_geocode`

### `osm` — Overpass API (verified live)

Input is the design wrinkle from `verticals.md`: tag filter + bbox, not a
URL. Response: `elements[]` = {type node|way|relation, id, lat/lon for a node
or center{lat,lon} for ways/relations (via `out center`), and tags{}.

Tags to lift (OSM tagging scheme — the record's real field list):

| Group | Keys |
| :-- | :-- |
| identity | `name`, `brand`, `operator` |
| category | `amenity`, `shop`, `leisure`, `craft`, `office`, `healthcare`, `tourism`, `cuisine`, `sport` |
| contact | `phone`, `contact:phone`, `website`, `contact:website`, `email`, `contact:email`, `facebook`, `instagram` |
| address | `addr:housenumber`, `addr:street`, `addr:city`, `addr:postcode`, `addr:country`, `addr:district` |
| access | `opening_hours`, `wheelchair`, `internet_access`, `outdoor_seating`, `takeaway`, `delivery` |

⚠ Probes: (1) overpass-api.de returned **406 without a User-Agent** — fine,
magpie's client always sends one; (2) `amenity=gym` is nearly dead — the
live tag is **`leisure=fitness_centre`** (3 hits in a 0.1° Bangkok bbox).
"Every gym in a city with phone numbers" stays the killer demo.

### `census_demographics` — ⚠ CORRECTION

`verticals.md` lists this as zero-key. Live probe 2026-12-28:
`api.census.gov` ACS5 now answers keyless calls with **HTTP 302 → "Missing
Key"** page. The zero-key claim is stale — this vertical moves to the
free-key/BYOK tier (like FRED) or gets dropped from Phase M.

If built (with key): ACS5 `get=B01003_001E (population), B19013_001E
(median household income), B01002_001E (median age), B25064_001E (median
gross rent), B25077_001E (median home value)`; geographies via
`for=state|county|tract&in=…`; response is `[[header],[values…]]` with
GEOID. Pair with `osm` (where) and this (who lives there).

### `nominatim_geocode` — verified live (jsonv2)

`GET /search?q=…&format=jsonv2&limit=1` → `{place_id, osm_type, osm_id,
lat, lon, display_name, name, category, type, addresstype, place_rank,
importance, boundingbox}` (+ `address{}` with `addressdetails=1`:
house_number, road, city, county, state, postcode, country). Max 1 rps —
already magpie's per-host cap. Utility vertical: normalize scraped
addresses → lat/lon.

## F. Phase N — `email_harvest` + `email_verify_lite` + `tech_stack` + `keyword_suggest`

### `email_harvest` (magpie-native, bounded walk of one domain)

- **Pages to walk** (candidate list + link-text match contact|team|about|impressum):
  `/`, `/contact`, `/contact-us`, `/about`, `/about-us`, `/team`, `/imprint`,
  `/kontakt`, `/support`, `/privacy`
- **Extraction surfaces:** `mailto:` hrefs; plain-text email regex with
  de-obfuscation ("name [at] domain [dot] com"); JSON-LD
  Organization/Person `email` and `contactPoint.email`; `og:email` meta
- **Record:** `domain`, `emails[] {address, page, source, context}`,
  `inferred_patterns[] {pattern: first|flast|firstlast|first_last|first.last,
  evidence, sample}` — pattern inference from ≥2 name→email pairs on /team
  pages (the thing Treg resells at $1–20/call)

### `email_verify_lite` (stdlib + DNS only)

`{address, syntax_ok, mx_ok, mx_hosts, disposable, role}` — syntax parse,
`net.LookupMX` (verified: `dig +short MX stripe.com` → aspmx.l.google.com
etc.), embedded disposable-domain list, role-account classification
(info@/sales@/support@). SMTP RCPT deliberately skipped (gray, flags IPs).

### `tech_stack` (rides magpie's own fetch; verified live 2026-12-28)

| Signal kind | Evidence seen today |
| :-- | :-- |
| headers | `server: cloudflare`; Shopify `server-timing: … theme;desc=…, pageType;desc=index` (allbirds.com) |
| DNS CNAME | `www.allbirds.com → shops.myshopify.com` |
| meta generator | `<meta name=generator content="WordPress 7.3-alpha-…">` (ma.tt) |
| asset paths | `wp-content/`, `wp-includes/` (WP); `/cdn/shop/`, `cdn.shopify.com` (Shopify) |
| platform endpoints | `/products.json` (Shopify), `/wp-json/` (WP) |
| framework markers | `__NEXT_DATA__`, `__NUXT__`, script hosts (unpkg, jsdelivr, analytics ids) |

Record: `domain, platforms[] {name, confidence, signals[] {kind, evidence}},
cdn, analytics[]`.

### `keyword_suggest` (unofficial autocomplete endpoints)

Verified live: `suggestqueries.google.com/complete/search?client=firefox&q=…`
→ `["query", ["suggestion", …]]`, **locale-sensitive** (Thai suggestions from
this IP). Same-shape endpoints to probe before building (standing rule):
Bing, YouTube (client=youtube), Amazon completion. Record:
`{query, engine, locale, suggestions[]}`. Unofficial endpoints — treat like
`steam` (the standing caveat in `verticals.md`).

## G. Already-covered niches — gap check (field maps read from `vertical/*.go`)

| Niche | Shipped record | Research gap worth one look |
| :-- | :-- | :-- |
| e-commerce | `productMap`: name, brand, price, currency, availability, url (ecommerce_product, shopify, ebay, etsy, woocommerce); amazon: title, sale+list price, rating, reviews, bullets, availability | **AggregateOffer** [^10]: `offers` currently takes the first element (`offersMap`); multi-merchant blocks (`lowPrice`/`highPrice`/`offerCount`) are the one unlifted standard |
| job postings | job_posting: title, organization, remote, locations, datePosted, validThrough, employmentType, salary, description | none — and JobPosting sits on 100K–1M domains [^6], the widest JSON-LD adoption measured |
| events | event: name, startDate, endDate, isOnline, location, offers, performers, organizer | none found |
| social | reddit (+ hackernews, youtube, stackoverflow) | stays skip — no zero-key structured sources |
| reviews (single site) | trustpilot: name, rating_value, review_count, reviews[author, rating, date, body] | generalized by D above |

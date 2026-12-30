package store

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/motherlodelab/magpie/embed"
)

const (
	defaultEmbedBatchSize   = 16
	maxEmbedBatchSize       = 16
	defaultMaxChunksPerDoc  = 16
	defaultChunkChars       = 1200
	defaultChunkOverlap     = 150
	defaultVectorSnippetLen = 200
	rrfK                    = 60.0
	rrfWeight               = 0.5
)

// EmbedIndexOptions configures IndexArchiveEmbeddings.
type EmbedIndexOptions struct {
	Limit           int
	BatchSize       int
	MaxChunksPerDoc int
	OnProgress      func(done, total int)
}

// EmbedIndexStats summarizes an IndexArchiveEmbeddings run.
type EmbedIndexStats struct {
	Indexed int    `json:"indexed"`
	Skipped int    `json:"skipped"`
	Chunks  int    `json:"chunks"`
	Pending int    `json:"pending"`
	Model   string `json:"model"`
}

// ArchiveEmbedStatus reports how many archive_docs rows have embeddings for
// model and how many remain pending. When model is empty, any model counts as
// indexed.
func (d *DB) ArchiveEmbedStatus(model string) (indexedDocs int, pendingDocs int, err error) {
	if model == "" {
		if err := d.db.QueryRow(`SELECT COUNT(DISTINCT e.aid)
			FROM archive_embeddings e
			JOIN archive_docs d ON d.aid = e.aid`).Scan(&indexedDocs); err != nil {
			return 0, 0, fmt.Errorf("store: archive embed status: %w", err)
		}
		if err := d.db.QueryRow(`SELECT COUNT(*) FROM archive_docs d
			WHERE NOT EXISTS (SELECT 1 FROM archive_embeddings e WHERE e.aid = d.aid)`).Scan(&pendingDocs); err != nil {
			return 0, 0, fmt.Errorf("store: archive embed status: %w", err)
		}
		return indexedDocs, pendingDocs, nil
	}
	if err := d.db.QueryRow(`SELECT COUNT(DISTINCT e.aid)
		FROM archive_embeddings e
		JOIN archive_docs d ON d.aid = e.aid
		WHERE e.model = ?`, model).Scan(&indexedDocs); err != nil {
		return 0, 0, fmt.Errorf("store: archive embed status: %w", err)
	}
	if err := d.db.QueryRow(`SELECT COUNT(*) FROM archive_docs d
		WHERE NOT EXISTS (SELECT 1 FROM archive_embeddings e WHERE e.aid = d.aid AND e.model = ?)`, model).Scan(&pendingDocs); err != nil {
		return 0, 0, fmt.Errorf("store: archive embed status: %w", err)
	}
	return indexedDocs, pendingDocs, nil
}

type embedDocCandidate struct {
	aid         int64
	title       string
	body        string
	contentHash string
	chunks      []string
	vecs        [][]float32
	got         int
}

type chunkTask struct {
	doc      *embedDocCandidate
	chunkIdx int
	text     string
}

// IndexArchiveEmbeddings computes and stores dense embeddings for archive_docs
// rows that are missing or whose content_hash changed for p.Model().
// Unchanged docs are skipped with zero embed calls.
func (d *DB) IndexArchiveEmbeddings(ctx context.Context, p embed.Provider, opts EmbedIndexOptions) (EmbedIndexStats, error) {
	if p == nil {
		return EmbedIndexStats{}, fmt.Errorf("store: index archive embeddings: provider is nil")
	}
	model := strings.TrimSpace(p.Model())
	if model == "" {
		return EmbedIndexStats{}, fmt.Errorf("store: index archive embeddings: provider model is empty")
	}
	batchSize := opts.BatchSize
	if batchSize <= 0 || batchSize > maxEmbedBatchSize {
		batchSize = defaultEmbedBatchSize
	}
	maxChunks := opts.MaxChunksPerDoc
	if maxChunks <= 0 {
		maxChunks = defaultMaxChunksPerDoc
	}

	stats := EmbedIndexStats{Model: model}

	rows, err := d.db.QueryContext(ctx, `SELECT d.aid, d.title, d.body, COALESCE(e.content_hash, '')
		FROM archive_docs d
		LEFT JOIN archive_embeddings e ON e.aid = d.aid AND e.chunk_idx = 0 AND e.model = ?
		ORDER BY d.aid ASC`, model)
	if err != nil {
		return stats, fmt.Errorf("store: index archive embeddings: %w", err)
	}
	var todo []*embedDocCandidate
	for rows.Next() {
		var aid int64
		var title, body, existingHash string
		if err := rows.Scan(&aid, &title, &body, &existingHash); err != nil {
			_ = rows.Close() //nolint:errcheck // read-only cleanup
			return stats, fmt.Errorf("store: index archive embeddings: %w", err)
		}
		combined := title + "\n" + body
		hash := sha256Hex(combined)
		if existingHash == hash {
			stats.Skipped++
			continue
		}
		chunks := chunkArchiveText(combined, defaultChunkChars, defaultChunkOverlap, maxChunks)
		if len(chunks) == 0 {
			stats.Skipped++
			continue
		}
		todo = append(todo, &embedDocCandidate{
			aid:         aid,
			title:       title,
			body:        body,
			contentHash: hash,
			chunks:      chunks,
			vecs:        make([][]float32, len(chunks)),
		})
	}
	rerr := rows.Err()
	_ = rows.Close() //nolint:errcheck // must close before writing on single-conn DB
	if rerr != nil {
		return stats, fmt.Errorf("store: index archive embeddings: %w", rerr)
	}

	if opts.Limit > 0 && len(todo) > opts.Limit {
		todo = todo[:opts.Limit]
	}
	total := len(todo)
	if total == 0 {
		_, pending, serr := d.ArchiveEmbedStatus(model)
		if serr != nil {
			return stats, serr
		}
		stats.Pending = pending
		return stats, nil
	}

	batch := make([]chunkTask, 0, batchSize)
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("store: index archive embeddings: %w", err)
		}
		texts := make([]string, len(batch))
		for i, task := range batch {
			texts[i] = task.text
		}
		vecs, err := p.Embed(ctx, texts)
		if err != nil {
			return fmt.Errorf("store: index archive embeddings: %w", err)
		}
		if len(vecs) != len(batch) {
			return fmt.Errorf("store: index archive embeddings: provider returned %d vectors for %d inputs", len(vecs), len(batch))
		}
		var completed []*embedDocCandidate
		for i, task := range batch {
			task.doc.vecs[task.chunkIdx] = vecs[i]
			task.doc.got++
			if task.doc.got == len(task.doc.chunks) {
				completed = append(completed, task.doc)
			}
		}
		for _, doc := range completed {
			if err := d.writeDocEmbeddings(ctx, doc.aid, model, doc.contentHash, doc.vecs); err != nil {
				return err
			}
			stats.Indexed++
			stats.Chunks += len(doc.vecs)
			doc.vecs = nil
			doc.chunks = nil
			if opts.OnProgress != nil {
				opts.OnProgress(stats.Indexed, total)
			}
		}
		batch = batch[:0]
		return nil
	}

	for _, doc := range todo {
		for idx, chunk := range doc.chunks {
			batch = append(batch, chunkTask{doc: doc, chunkIdx: idx, text: chunk})
			if len(batch) >= batchSize {
				if err := flush(); err != nil {
					return stats, err
				}
			}
		}
	}
	if err := flush(); err != nil {
		return stats, err
	}

	_, pending, err := d.ArchiveEmbedStatus(model)
	if err != nil {
		return stats, err
	}
	stats.Pending = pending
	return stats, nil
}

func (d *DB) writeDocEmbeddings(ctx context.Context, aid int64, model, contentHash string, vecs [][]float32) error {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("store: write archive embeddings: %w", err)
	}
	defer func() { _ = tx.Rollback() }() //nolint:errcheck // no-op after Commit

	if _, err := tx.ExecContext(ctx, `DELETE FROM archive_embeddings WHERE aid = ? AND model = ?`, aid, model); err != nil {
		return fmt.Errorf("store: write archive embeddings: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `INSERT INTO archive_embeddings(aid, chunk_idx, model, dims, vec, norm, content_hash, indexed_at)
		VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		return fmt.Errorf("store: write archive embeddings: %w", err)
	}
	defer func() { _ = stmt.Close() }() //nolint:errcheck // statement cleanup

	ts := nowUTC()
	for idx, v := range vecs {
		raw := embed.EncodeFloat32LE(v)
		norm := embed.L2Norm(v)
		if _, err := stmt.ExecContext(ctx, aid, idx, model, len(v), raw, float64(norm), contentHash, ts); err != nil {
			return fmt.Errorf("store: write archive embeddings: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("store: write archive embeddings: %w", err)
	}
	return nil
}

type vecDocMatch struct {
	hit        ArchiveHit
	body       string
	similarity float64
}

// SearchArchiveSemantic performs pure cosine-similarity search over stored
// archive_embeddings for model, applying the same Kind and RunID filters as
// SearchArchive.
func (d *DB) SearchArchiveSemantic(ctx context.Context, qVec []float32, model string, o ArchiveQuery) ([]ArchiveHit, error) {
	if !validArchiveKinds[o.Kind] {
		return nil, fmt.Errorf("store: archive: invalid kind %q (want snapshot|record|report)", o.Kind)
	}
	limit, offset := normalizeArchivePaging(o.Limit, o.Offset)
	if len(qVec) == 0 || strings.TrimSpace(model) == "" {
		return []ArchiveHit{}, nil
	}
	matches, _, err := d.scanArchiveEmbeddings(ctx, qVec, model, o)
	if err != nil {
		return nil, err
	}
	if offset >= len(matches) {
		return []ArchiveHit{}, nil
	}
	end := min(offset+limit, len(matches))
	out := make([]ArchiveHit, 0, end-offset)
	for _, m := range matches[offset:end] {
		h := m.hit
		h.Similarity = m.similarity
		h.Score = m.similarity
		h.Snippet = buildVectorSnippet(h.Title, m.body, defaultVectorSnippetLen)
		out = append(out, h)
	}
	return out, nil
}

// SearchArchiveHybrid fuses FTS5 BM25 search with dense cosine-similarity
// search via Reciprocal Rank Fusion (k = 60, w_bm25 = 0.5, w_vec = 0.5).
//
// When q is empty, returns pure vector search results (same as
// SearchArchiveSemantic). When qVec is empty or no archive_embeddings rows
// exist for model, degrades transparently to FTS5 SearchArchive.
func (d *DB) SearchArchiveHybrid(ctx context.Context, q string, qVec []float32, model string, o ArchiveQuery) ([]ArchiveHit, error) {
	if !validArchiveKinds[o.Kind] {
		return nil, fmt.Errorf("store: archive: invalid kind %q (want snapshot|record|report)", o.Kind)
	}
	qTrim := strings.TrimSpace(q)
	if qTrim == "" {
		if len(qVec) == 0 {
			return nil, ErrEmptyArchiveQuery
		}
		return d.SearchArchiveSemantic(ctx, qVec, model, o)
	}
	if len(qVec) == 0 || strings.TrimSpace(model) == "" {
		return d.SearchArchive(q, o)
	}

	limit, offset := normalizeArchivePaging(o.Limit, o.Offset)
	vecMatches, totalVecRows, err := d.scanArchiveEmbeddings(ctx, qVec, model, o)
	if err != nil {
		return nil, err
	}
	if totalVecRows == 0 {
		return d.SearchArchive(q, o)
	}

	candidateLimit := max(limit*4, 50)
	ftsHits, err := d.searchArchiveFTS(q, o, candidateLimit, 0)
	if err != nil {
		return nil, err
	}

	if len(vecMatches) > candidateLimit {
		vecMatches = vecMatches[:candidateLimit]
	}

	rankBM25 := make(map[int64]int, len(ftsHits))
	byAID := make(map[int64]ArchiveHit, len(ftsHits)+len(vecMatches))
	for i, h := range ftsHits {
		rankBM25[h.AID] = i + 1
		byAID[h.AID] = h
	}

	rankVec := make(map[int64]int, len(vecMatches))
	simByAID := make(map[int64]float64, len(vecMatches))
	for i, m := range vecMatches {
		rankVec[m.hit.AID] = i + 1
		simByAID[m.hit.AID] = m.similarity
		if _, exists := byAID[m.hit.AID]; !exists {
			h := m.hit
			h.Snippet = buildVectorSnippet(h.Title, m.body, defaultVectorSnippetLen)
			byAID[h.AID] = h
		}
	}

	fused := make([]ArchiveHit, 0, len(byAID))
	for aid, h := range byAID {
		var score float64
		if r, ok := rankBM25[aid]; ok {
			score += rrfWeight / (rrfK + float64(r))
		}
		if r, ok := rankVec[aid]; ok {
			score += rrfWeight / (rrfK + float64(r))
		}
		h.Score = score
		if sim, ok := simByAID[aid]; ok {
			h.Similarity = sim
		}
		fused = append(fused, h)
	}

	slices.SortFunc(fused, func(a, b ArchiveHit) int {
		if c := cmp.Compare(b.Score, a.Score); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Similarity, a.Similarity); c != 0 {
			return c
		}
		return cmp.Compare(a.AID, b.AID)
	})

	if offset >= len(fused) {
		return []ArchiveHit{}, nil
	}
	end := min(offset+limit, len(fused))
	return fused[offset:end], nil
}

func (d *DB) scanArchiveEmbeddings(ctx context.Context, qVec []float32, model string, o ArchiveQuery) ([]vecDocMatch, int, error) {
	qNorm := embed.L2Norm(qVec)
	if qNorm <= 0 {
		return nil, 0, nil
	}

	var b strings.Builder
	b.WriteString(`SELECT d.aid, d.kind, d.url, d.run_id, d.checked_at, d.title, d.body, e.vec, e.norm
		FROM archive_embeddings e
		JOIN archive_docs d ON d.aid = e.aid
		WHERE e.model = ?`)
	args := []any{model}

	if o.Kind != "" {
		b.WriteString(` AND d.kind = ?`)
		args = append(args, o.Kind)
	}
	if o.RunID != "" {
		b.WriteString(` AND (d.run_id = ? OR (d.kind = 'snapshot' AND EXISTS (
			SELECT 1 FROM run_snapshots rs
			WHERE rs.run_id = ? AND d.source_key = rs.url_hash || ':' || rs.checked_at
		)))`)
		args = append(args, o.RunID, o.RunID)
	}

	rows, err := d.db.QueryContext(ctx, b.String(), args...)
	if err != nil {
		return nil, 0, fmt.Errorf("store: scan archive embeddings: %w", err)
	}
	defer func() { _ = rows.Close() }() //nolint:errcheck // read-only cleanup

	best := make(map[int64]vecDocMatch)
	totalRows := 0
	for rows.Next() {
		var h ArchiveHit
		var body string
		var vecBlob []byte
		var norm float64
		if err := rows.Scan(&h.AID, &h.Kind, &h.URL, &h.RunID, &h.CheckedAt, &h.Title, &body, &vecBlob, &norm); err != nil {
			return nil, 0, fmt.Errorf("store: scan archive embeddings: %w", err)
		}
		totalRows++
		vec := embed.DecodeFloat32LE(vecBlob)
		sim := embed.CosineSimilarity(qVec, qNorm, vec, float32(norm))
		if sim <= 0 {
			continue
		}
		if prev, ok := best[h.AID]; !ok || sim > prev.similarity {
			best[h.AID] = vecDocMatch{hit: h, body: body, similarity: sim}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("store: scan archive embeddings: %w", err)
	}

	out := make([]vecDocMatch, 0, len(best))
	for _, m := range best {
		out = append(out, m)
	}
	slices.SortFunc(out, func(a, b vecDocMatch) int {
		if c := cmp.Compare(b.similarity, a.similarity); c != 0 {
			return c
		}
		return cmp.Compare(a.hit.AID, b.hit.AID)
	})
	return out, totalRows, nil
}

// chunkArchiveText splits text into overlapping rune windows capped at maxChunks.
func chunkArchiveText(text string, chunkChars, overlapChars, maxChunks int) []string {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	runes := []rune(text)
	if len(runes) <= chunkChars || chunkChars <= 0 {
		return []string{text}
	}
	step := chunkChars - overlapChars
	if step <= 0 {
		step = chunkChars
	}
	var chunks []string
	for start := 0; start < len(runes) && len(chunks) < maxChunks; start += step {
		end := min(start+chunkChars, len(runes))
		part := strings.TrimSpace(string(runes[start:end]))
		if part != "" {
			chunks = append(chunks, part)
		}
		if end == len(runes) {
			break
		}
	}
	return chunks
}

// buildVectorSnippet produces a clean, plain-text excerpt without raw HTML tags.
func buildVectorSnippet(title, body string, maxRunes int) string {
	clean := stripHTMLTags(body)
	clean = strings.Join(strings.Fields(clean), " ")
	if clean == "" {
		clean = strings.Join(strings.Fields(stripHTMLTags(title)), " ")
	}
	if maxRunes <= 0 || utf8.RuneCountInString(clean) <= maxRunes {
		return clean
	}
	runes := []rune(clean)
	cut := maxRunes
	for cut > maxRunes/2 && runes[cut] != ' ' {
		cut--
	}
	if runes[cut] != ' ' {
		cut = maxRunes
	}
	return strings.TrimSpace(string(runes[:cut])) + "…"
}

func stripHTMLTags(s string) string {
	if !strings.ContainsRune(s, '<') {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	inTag := false
	for _, r := range s {
		switch r {
		case '<':
			inTag = true
		case '>':
			if inTag {
				inTag = false
				b.WriteByte(' ')
			} else {
				b.WriteRune(r)
			}
		default:
			if !inTag {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

package embed

import (
	"encoding/binary"
	"math"
)

// EncodeFloat32LE packs a float32 slice into little-endian IEEE-754 bytes.
func EncodeFloat32LE(v []float32) []byte {
	if len(v) == 0 {
		return nil
	}
	buf := make([]byte, len(v)*4)
	for i, f := range v {
		binary.LittleEndian.PutUint32(buf[i*4:], math.Float32bits(f))
	}
	return buf
}

// DecodeFloat32LE unpacks little-endian IEEE-754 bytes into a float32 slice.
// Returns nil on empty input or lengths not divisible by 4.
func DecodeFloat32LE(b []byte) []float32 {
	if len(b) == 0 || len(b)%4 != 0 {
		return nil
	}
	out := make([]float32, len(b)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[i*4:]))
	}
	return out
}

// L2Norm computes the Euclidean norm of v.
func L2Norm(v []float32) float32 {
	var sum float64
	for _, f := range v {
		d := float64(f)
		sum += d * d
	}
	return float32(math.Sqrt(sum))
}

// CosineSimilarity computes the cosine similarity between a and b using
// precomputed L2 norms. Returns 0 when either vector is empty, dimensions
// mismatch, or either norm is non-positive or NaN.
func CosineSimilarity(a []float32, normA float32, b []float32, normB float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	na, nb := float64(normA), float64(normB)
	if na <= 0 || nb <= 0 || math.IsNaN(na) || math.IsNaN(nb) || math.IsInf(na, 0) || math.IsInf(nb, 0) {
		return 0
	}
	var dot float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
	}
	return dot / (na * nb)
}

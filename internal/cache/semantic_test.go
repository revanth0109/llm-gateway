package cache

import (
	"testing"
	"time"
)

func TestSemanticSimilarityHit(t *testing.T) {
	s := NewSemantic(10)
	prompt := "What is the capital of France?"
	s.Store("k1", "m1", prompt, []byte(`{"ok":true}`), time.Minute)

	got, ok := s.Lookup("m1", "Whats the capital of France?", 0.75)
	if !ok {
		score := Similarity(prompt, "Whats the capital of France?")
		t.Fatalf("similar prompt missed (similarity %.3f)", score)
	}
	if string(got) != `{"ok":true}` {
		t.Fatalf("value = %q", got)
	}
	if _, ok := s.Lookup("other-model", "Whats the capital of France?", 0.75); ok {
		t.Fatal("a different model must not hit")
	}
	if _, ok := s.Lookup("m1", "Write a poem about the sea", 0.75); ok {
		t.Fatal("a different prompt must not hit")
	}
}

func TestSemanticExpiryAndLimit(t *testing.T) {
	s := NewSemantic(2)
	s.Store("a", "m", "alpha beta gamma delta", []byte("1"), time.Millisecond)
	s.Store("b", "m", "one two three four", []byte("2"), time.Minute)
	s.Store("c", "m", "red green blue yellow", []byte("3"), time.Minute)
	if s.Len() != 2 {
		t.Fatalf("len = %d, want 2", s.Len())
	}
	if _, ok := s.Lookup("m", "alpha beta gamma delta", 0.9); ok {
		t.Fatal("evicted entry must miss")
	}
	time.Sleep(5 * time.Millisecond)
	if _, ok := s.Lookup("m", "one two three four", 0.99); !ok {
		t.Fatal("fresh entry must hit")
	}
}

func TestSemanticVectorHit(t *testing.T) {
	s := NewSemantic(10)
	s.StoreVector("k1", "m1", []float32{1, 0, 0}, []byte(`{"ok":true}`), time.Minute)

	got, ok := s.LookupVector("m1", []float32{0.9, 0.1, 0}, 0.9)
	if !ok || string(got) != `{"ok":true}` {
		t.Fatalf("close vector missed: ok=%v value=%q", ok, got)
	}
	if _, ok := s.LookupVector("m1", []float32{0, 1, 0}, 0.9); ok {
		t.Fatal("far vector must miss")
	}
	if _, ok := s.LookupVector("other-model", []float32{1, 0, 0}, 0.9); ok {
		t.Fatal("a different model must not hit")
	}
	if _, ok := s.LookupVector("m1", []float32{1, 0}, 0.9); ok {
		t.Fatal("a vector of another size must miss")
	}
}

func TestSemanticThreshold(t *testing.T) {
	a := "Summarize the quarterly sales report for the north region."
	b := "Please summarize the quarterly sales report for the north region."
	if Similarity(a, b) < 0.6 {
		t.Fatalf("expected fairly high similarity, got %.3f", Similarity(a, b))
	}
	if Similarity(a, "What is the weather in Paris?") > 0.2 {
		t.Fatalf("unrelated prompts must score low, got %.3f", Similarity(a, "What is the weather in Paris?"))
	}
}

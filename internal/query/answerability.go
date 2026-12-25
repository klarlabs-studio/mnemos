package query

import (
	"strings"
	"time"

	"go.klarlabs.de/mnemos/internal/clock"
	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/store/lexquery"
)

// Answerability (#612). Recall used to decline in prose ("none are
// relevant", or an LLM saying the claims do not address the question) while
// its structured result still carried unrelated beliefs, their timeline and a
// nonzero confidence, and an agent reading the structure took those for
// support. Recall now states the verdict explicitly.
//
// The verdict has two outcomes and is deterministic. A belief supports the
// question only when its text contains EVERY content term of the question,
// after dropping the words that frame a question rather than name what it
// asks about. Partial coverage is exactly the lexical-distractor shape: "Wren
// writes structured JSON logs" shares two of the three terms of "Where does
// Wren ship its logs?" and answers nothing. A word check cannot tell that
// distractor from a paraphrase that does answer ("Who is responsible for
// Cobalt billing?" against "Priya Raman owns the Cobalt billing service"), so
// the paraphrase grades insufficient_evidence too; recall then shows the
// closest beliefs as related, marked as not evidence (#612). Ranking is not
// changed here: the verdict reads the ranked set recall already produced.

// questionFrameWords frame a question without naming what it asks about:
// interrogative quantifiers, light verbs and deictic time words. They are
// dropped from the question before coverage is measured, because a stored
// answer states the fact ("Pylon requires two approvals") and not the
// question's frame ("how many approvals does a Pylon pull request need").
// lexquery's stopwords (what, which, who, how, does, …) are dropped as well.
var questionFrameWords = map[string]struct{}{
	"many": {}, "much": {}, "long": {}, "often": {},
	"use": {}, "uses": {}, "used": {}, "using": {},
	"need": {}, "needs": {}, "get": {}, "gets": {},
	"called": {}, "now": {}, "currently": {}, "today": {},
	// "What happened with X", "tell me about X", "what do we know about X"
	// ask for whatever is known; no stored fact repeats the verb (#634).
	"happen": {}, "happens": {}, "happened": {}, "happening": {},
	"tell": {}, "know": {},
}

// answerTerms returns the normalised content terms of s. A question drops
// its frame words; a belief keeps every content word it has.
func answerTerms(s string, question bool) []string {
	out := []string{}
	seen := map[string]struct{}{}
	for _, t := range lexquery.Terms(s) {
		if lexquery.IsStopword(t) {
			// Terms keeps stopwords when nothing else is left; a question
			// made only of function words names nothing to support.
			continue
		}
		if _, frame := questionFrameWords[t]; question && frame {
			continue
		}
		st := stemTerm(t)
		if _, dup := seen[st]; dup {
			continue
		}
		seen[st] = struct{}{}
		out = append(out, st)
	}
	return out
}

// stemTerm folds the inflections that separate a question from the sentence
// that answers it (renamed/rename, launches/launch, dropped/drop,
// enabled/enables). It is a normaliser for equality, not a linguistic stem.
func stemTerm(t string) string {
	switch {
	case len(t) > 5 && strings.HasSuffix(t, "ing"):
		t = strings.TrimSuffix(t, "ing")
	case len(t) > 4 && strings.HasSuffix(t, "ed"):
		t = strings.TrimSuffix(t, "ed")
	case len(t) > 4 && strings.HasSuffix(t, "es"):
		t = strings.TrimSuffix(t, "es")
	case len(t) > 3 && strings.HasSuffix(t, "s") && !strings.HasSuffix(t, "ss"):
		t = strings.TrimSuffix(t, "s")
	}
	if len(t) > 3 && strings.HasSuffix(t, "e") {
		t = strings.TrimSuffix(t, "e")
	}
	return undouble(t)
}

// undouble drops a doubled final consonant from every word, with or without
// a suffix, so both sides fold alike: "dropped" → "dropp" → "drop", and
// "installed" and "install" both → "instal" (#622 review; undoubling only
// after a suffix left "install" unfolded and failed the strict rule).
func undouble(t string) string {
	n := len(t)
	if n >= 3 && t[n-1] == t[n-2] && !strings.ContainsRune("aeiou", rune(t[n-1])) {
		return t[:n-1]
	}
	return t
}

// TermCoverage is the share of question's content terms that text contains,
// in [0, 1]. A question with no content terms covers nothing.
func TermCoverage(question, text string) float64 {
	q := answerTerms(question, true)
	if len(q) == 0 {
		return 0
	}
	have := map[string]struct{}{}
	for _, t := range answerTerms(text, false) {
		have[t] = struct{}{}
	}
	hit := 0
	for _, t := range q {
		if _, ok := have[t]; ok {
			hit++
		}
	}
	return float64(hit) / float64(len(q))
}

// assessAnswerability grades a recalled answer against its question and
// fills the answerability fields. Claims is left exactly as ranked.
func assessAnswerability(question string, ans domain.Answer, now time.Time) domain.Answer {
	ans.ClaimTermCoverage = make(map[string]float64, len(ans.Claims))
	ans.SupportingClaimIDs = nil
	var supporting []domain.Claim
	for _, c := range ans.Claims {
		cov := TermCoverage(question, c.Text)
		ans.ClaimTermCoverage[c.ID] = cov
		if cov >= 1 {
			supporting = append(supporting, c)
			ans.SupportingClaimIDs = append(ans.SupportingClaimIDs, c.ID)
		}
	}
	if len(supporting) == 0 {
		ans.Answerability = domain.AnswerabilityInsufficientEvidence
		ans.SupportConfidence = 0
		return ans
	}
	ans.Answerability = domain.AnswerabilitySupported
	ans.SupportConfidence = computeConfidence(supporting, ContradictionsTouching(ans.Contradictions, ans.SupportingClaimIDs), now)
	return ans
}

// ConfidenceOver is the answer-confidence blend over claims, counting only
// the contradictions that touch them; 0 for no claims. A surface that returns
// a subset of what recall judged (REST after filters and top_k) scores what
// it returns with it, so its confidence describes the beliefs it shows.
func ConfidenceOver(claims []domain.Claim, contradictions []domain.Relationship) float64 {
	if len(claims) == 0 {
		return 0
	}
	ids := make([]string, 0, len(claims))
	for _, c := range claims {
		ids = append(ids, c.ID)
	}
	return computeConfidence(claims, ContradictionsTouching(contradictions, ids), clock.Now().UTC())
}

// ContradictionsTouching returns the relationships in rels with an endpoint
// in ids.
func ContradictionsTouching(rels []domain.Relationship, ids []string) []domain.Relationship {
	if len(rels) == 0 || len(ids) == 0 {
		return nil
	}
	in := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		in[id] = struct{}{}
	}
	var out []domain.Relationship
	for _, r := range rels {
		_, from := in[r.FromClaimID]
		_, to := in[r.ToClaimID]
		if from || to {
			out = append(out, r)
		}
	}
	return out
}

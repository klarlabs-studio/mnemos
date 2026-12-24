package extract

import (
	"slices"
	"testing"
)

// TestEngineExtract_BindsShortAnswerToItsQuestion pins #611's extraction
// stage. A fact stated as the answer to a question used to split into two
// claims that each lost it: the question stored as a "fact" with its question
// mark stripped, and an answer with no subject ("3 per region"), or no answer
// at all when the reply was a bare identifier ("eu-west-1" is dropped as
// structural noise). Recall could then find neither: the question carries no
// value and the answer carries no subject.
func TestEngineExtract_BindsShortAnswerToItsQuestion(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    []string
		notWant []string
	}{
		{
			name: "user answers the assistant's how-many question",
			content: "assistant: How many canary rollouts can orders-api run at once?\n" +
				"user: 3 per region.",
			want:    []string{"How many canary rollouts can orders-api run at once? 3 per region"},
			notWant: []string{"How many canary rollouts can orders-api run at once", "3 per region"},
		},
		{
			name: "assistant answers the user's what's question",
			content: "user: what's the canary limit for orders-api?\n" +
				"assistant: 3 concurrent rollouts per region.",
			want:    []string{"what's the canary limit for orders-api? 3 concurrent rollouts per region"},
			notWant: []string{"3 concurrent rollouts per region"},
		},
		{
			name: "a bare identifier answer is kept with its question",
			content: "user: Which region hosts the orders-api primary database?\n" +
				"assistant: eu-west-1.",
			want:    []string{"Which region hosts the orders-api primary database? eu-west-1"},
			notWant: []string{"Which region hosts the orders-api primary database"},
		},
		{
			name: "earlier sentences on the question's line are extracted as before",
			content: "assistant: The rollout freeze ends on Monday. How many canary rollouts can orders-api run at once?\n" +
				"user: 3 per region.",
			want: []string{
				"The rollout freeze ends on Monday",
				"How many canary rollouts can orders-api run at once? 3 per region",
			},
		},
		{
			name: "pronouns are attributed per speaker",
			content: "assistant: What is your on-call rotation length?\n" +
				"user: One week.",
			want: []string{"What is the user's on-call rotation length? One week"},
		},
		{
			name: "a reply that asserts something stands on its own",
			content: "user: What does the orders-api deploy pipeline allow?\n" +
				"assistant: The orders-api deploy pipeline allows 3 concurrent canary rollouts per region.",
			want: []string{"The orders-api deploy pipeline allows 3 concurrent canary rollouts per region"},
			notWant: []string{
				"What does the orders-api deploy pipeline allow? The orders-api deploy pipeline allows 3 concurrent canary rollouts per region",
			},
		},
		{
			name: "a request is not a question that seeks a value",
			content: "user: can you run the tests?\n" +
				"assistant: Sure, running them now.",
			notWant: []string{"can the assistant run the tests? Sure, running them now"},
		},
		{
			name: "a non-answer is not bound",
			content: "user: Which region hosts the orders-api primary database?\n" +
				"assistant: Not sure.",
			notWant: []string{"Which region hosts the orders-api primary database? Not sure"},
		},
		{
			name: "a non-answer with more words is not bound",
			content: "user: Which region hosts the orders-api primary database?\n" +
				"assistant: Not sure yet.",
			notWant: []string{"Which region hosts the orders-api primary database? Not sure yet"},
		},
		{
			name: "a non-answer followed by an apology is not bound",
			content: "user: Which region hosts the orders-api primary database?\n" +
				"assistant: no idea, sorry.",
			notWant: []string{"Which region hosts the orders-api primary database? no idea, sorry"},
		},
		{
			name: "a non-answer that only starts like one word of an entry is still an answer",
			content: "user: Which flag guards the orders-api canaries?\n" +
				"assistant: notary-check.",
			want: []string{"Which flag guards the orders-api canaries? notary-check"},
		},
		{
			name: "a period inside a host name does not end the question",
			content: "assistant: Which port does api.example.com listen on?\n" +
				"user: 8443.",
			want: []string{"Which port does api.example.com listen on? 8443"},
		},
		{
			name: "a period inside a version does not end the question",
			content: "assistant: Which flag did release v2.3 remove?\n" +
				"user: The legacy auth flag.",
			want: []string{"Which flag did release v2.3 remove? The legacy auth flag"},
		},
		{
			name: "an acknowledgement is not bound",
			content: "user: What about the orders-api canaries?\n" +
				"assistant: Okay, checking now.",
			notWant: []string{"What about the orders-api canaries? Okay, checking now"},
		},
		{
			name: "the same speaker continuing is not an answer",
			content: "user: How many canary rollouts can orders-api run at once?\n" +
				"user: 3 per region, I think.",
			notWant: []string{"How many canary rollouts can orders-api run at once? 3 per region, the user think"},
		},
		{
			name: "unlabelled text is untouched",
			content: "How many canary rollouts can orders-api run at once?\n" +
				"3 per region.",
			notWant: []string{"How many canary rollouts can orders-api run at once? 3 per region"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractTexts(t, tt.content)
			for _, w := range tt.want {
				if !slices.Contains(got, w) {
					t.Errorf("missing claim %q\n got: %q", w, got)
				}
			}
			for _, nw := range tt.notWant {
				if slices.Contains(got, nw) {
					t.Errorf("unexpected claim %q\n got: %q", nw, got)
				}
			}
		})
	}
}

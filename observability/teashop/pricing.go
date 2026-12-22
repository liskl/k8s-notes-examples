package main

import (
	"context"
	"crypto/sha256"
	"log/slog"
	"net/http"
	"strconv"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
)

var centsPerTin = map[string]int{"sencha": 460, "assam": 380, "oolong": 620, "matcha": 900}

// quote answers GET /quote?tea=sencha&tier=gold&quantity=2.
func quote(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tea, tier := r.FormValue("tea"), r.FormValue("tier")
	quantity, _ := strconv.Atoi(r.FormValue("quantity"))
	cents := priceOrder(ctx, tea, tier, quantity)
	slog.InfoContext(ctx, "order priced", "tea", tea, "tier", tier, "cents", cents)
	reply(w, map[string]int{"cents": cents})
}

//go:noinline
func priceOrder(ctx context.Context, tea, tier string, quantity int) int {
	_, span := tracer.Start(ctx, "price order",
		trace.WithAttributes(attribute.String("teashop.tier", tier)))
	defer span.End()

	cents := centsPerTin[tea] * quantity
	if tier == "gold" && on("slow") {
		cents -= cents * loyaltyDiscount(pastOrders(level("slow")*1000)) / 100
	}
	sealQuote(cents)
	return cents
}

// loyaltyDiscount is the slow fault: gold customers get up to 10 percent off, more if they are
// loyal to one tea. To find that tea it reads the whole history again for every order in it.
// Twice the history takes four times as long. The span above says how long, and not why.
//
// Counting in one pass is the fix: var count [256]int, then count[tea]++ for each order.
//
//go:noinline
func loyaltyDiscount(history []byte) int {
	favourite := 0
	for _, tea := range history {
		same := 0
		for _, other := range history {
			if other == tea {
				same++
			}
		}
		favourite = max(favourite, same)
	}
	return 10 * favourite / max(len(history), 1)
}

// pastOrders makes up a history, one byte an order. Every third one is the same tea.
func pastOrders(n int64) []byte {
	history := make([]byte, n)
	for i := range history {
		if i%3 != 0 {
			history[i] = byte(i % 7)
		}
	}
	return history
}

// sealQuote is honest work: a few milliseconds of CPU for every quote, so a healthy profile is
// not empty and has something to compare with.
//
//go:noinline
func sealQuote(cents int) [32]byte {
	seal := sha256.Sum256([]byte(strconv.Itoa(cents)))
	for range 30_000 {
		seal = sha256.Sum256(seal[:])
	}
	return seal
}

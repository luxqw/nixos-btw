package main

// Offers (dispatcher T2.5): one Telegram message with action buttons that the gateway wants sent at once. The first user
// is a voice launch request («запусти тред в проекте X: …»): the gateway stores «Запустить тред в «X»: …?» with ONE
// button «Запустить», and statusbot only delivers it. Nothing starts until the owner taps; the tap is the digest's
// "a:<id>" callback (digest.go), so the gateway runs only ids it issued and the outcome line comes from the outcome
// poller. The gateway's T2.6 close prompts use the same channel.
//
//	GET  {botUrl}/bot/offers          {"offers":[{"id","kind","text","buttons":[{"label","action_id","row"}]}]}
//	POST {botUrl}/bot/offers/<id>/sent {}   the ack, after the message went out
//
// It is the generic offerPoller of away.go (at-least-once, an ack that failed is retried without sending the message
// twice, no new config key, no quiet hours: owner decision R3).

import (
	"html"
	"regexp"
	"strings"
	"time"
)

// offerPollSeconds is how often /bot/offers is read: a launch button is on the phone within about ten seconds of the
// voice request.
const offerPollSeconds = 10

var offerIDRe = regexp.MustCompile(`^[0-9a-f]{12}$`)

func newOfferPoller(a *approver) *offerPoller {
	return &offerPoller{a: a, name: "offers", path: "/bot/offers", key: "offers", idRe: offerIDRe, render: renderOffer,
		sent: map[string]time.Time{}}
}

// renderOffer is the offer's sections when the gateway sent them (a launch offer: bold head, dim meta, the whole brief in an
// expandable quote; sections.go), else the gateway's text as plain escaped lines (the gateway cleans and redacts them), with
// its buttons.
func renderOffer(o offer) (string, string) {
	if rich, ok := renderRich(o.richMessage); ok {
		return rich, buttonsKeyboard(o.Buttons, maxQuestionRows)
	}
	text := html.EscapeString(strings.TrimSpace(cutRunes(o.Text, maxOfferRunes)))
	return text, buttonsKeyboard(o.Buttons, maxQuestionRows)
}

package sponsor

import (
	"regexp"
	"strings"
)

// Kinds of website that can't have the sign, told by what a home page says of
// itself. It is a rule of words, and no model is asked. A word that speaks for
// itself counts in the title or the description; further down it takes several
// different ones, because an honest page can have one of them.

type bannedKind struct {
	name string
	// plain says what it is in its title or description, loud in its title
	// alone. more counts beside plain anywhere on the page, and enough is how
	// many different ones it takes.
	plain, loud, more *regexp.Regexp
	enough            int
}

// oneOf matches whole words. The group in each is the word that is counted, so
// that "bet" and "bets" are one.
func oneOf(words ...string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(?:^|[^\p{L}\p{N}])(?:` + strings.Join(words, "|") + `)(?:$|[^\p{L}\p{N}])`)
}

var bannedKinds = []bannedKind{
	{
		name: "gambling", enough: 3,
		plain: oneOf(`(casino)s?`, `(sports?book)s?`, `(betting)`, `(bookmaker)s?`, `(gambling)`, `(prediction market)s?`, `(lotter)(?:y|ies)`, `(free spins)`),
		loud:  oneOf(`(poker)`, `(slots)`, `(jackpot)s?`, `(lotto)`, `(bingo)`),
		more: oneOf(`(bet)s?`, `(slots)`, `(poker)`, `(roulette)`, `(blackjack)`, `(baccarat)`, `(jackpot)s?`, `(lotto)`, `(wager)(?:s|ing)?`, `(bookie)s?`, `(gambl)e`,
			`(deposit bonus)`, `(be ?gamble ?aware|gambleaware|gamcare|gamstop)`, `responsible (gaming|gambling)`, `(scratch ?card)s?`, `(parlay)s?`, `(bingo)`, `(odds)`),
	},
	{
		name: "crypto", enough: 3,
		plain: oneOf(`(crypto)(?:currency|currencies|s)?`, `(bitcoin)s?`, `(ethereum)`, `(block ?chain)s?`, `(nft)s?`, `(defi)`, `(web3)`, `(stablecoin)s?`, `(memecoin)s?`, `(altcoin)s?`),
		more: oneOf(`(btc)`, `(token sale)s?`, `(airdrop)s?`, `(usdc|usdt)`, `(on-?chain)`, `(staking)`, `(dex)`, `(solana)`, `(digital asset)s?`, `(dapp)s?`,
			`(self-custod)(?:y|ial)`, `(seed phrase)`),
	},
	{
		name: "politics", enough: 4,
		plain: oneOf(`(political party)`, `(democrats)`, `(republican)s?`, `(super pac)`, `(our candidates)`, `(authorized by any candidate)`,
			`(labour|conservative|green|reform|liberal|democratic|republican|libertarian|bharatiya janata|aam aadmi|congress|communist|socialist|freedom) party`),
		more: oneOf(`(manifesto)`, `(paid for by)`, `(pac)`, `(candidate)s?`, `(elect)(?:ed|ing)?`, `(congress)`, `(senate)`, `(parliament)`, `(mp)s?`,
			`(join the party|our party)`, `(chip in)`, `(conservative)s?`, `(progressive)s?`, `(liberal)s?`),
	},
	{
		name: "adult content", enough: 3,
		plain: oneOf(`(porn)(?:o|n)?`, `(pornography)`, `(xxx)`, `(sex cam)s?`, `(cam girl)s?`, `(hentai)`, `(escort)s? (?:service|agency|girls)`, `(onlyfans)`),
		more:  oneOf(`(nude)s?`, `(nsfw)`, `(milf)s?`, `(escort)s?`, `(erotic)a?`, `(webcam)s?`, `(over 18|18\+)`),
	},
}

// words are the different ones of a rule in a text.
func words(re *regexp.Regexp, text string, into map[string]bool) {
	if re == nil {
		return
	}

	// A match takes the sign after it along, so the next word may start there.
	for {
		at := re.FindStringSubmatchIndex(text)
		if at == nil {
			return
		}

		end := at[1]

		for i := 2; i+1 < len(at); i += 2 {
			if at[i] >= 0 {
				into[strings.ToLower(text[at[i]:at[i+1]])] = true
				end = max(at[i+1], at[0]+1)
			}
		}

		text = text[end:]
	}
}

// Banned names the kind of a home page that can't have the sign, or "". title
// and about are what the page says of itself, text the words that show on it.
func Banned(title, about, text string) string {
	for _, k := range bannedKinds {
		loud := map[string]bool{}
		words(k.plain, title+" . "+about, loud)
		words(k.loud, title, loud)

		if len(loud) > 0 {
			return k.name
		}

		all := map[string]bool{}
		words(k.plain, text, all)

		// Only a committee's own page has these words under it.
		if all["authorized by any candidate"] {
			return k.name
		}

		words(k.more, title+" . "+about+" . "+text, all)

		if len(all) >= k.enough {
			return k.name
		}
	}

	return ""
}

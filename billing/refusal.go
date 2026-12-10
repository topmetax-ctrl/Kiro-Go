package billing

// Refusal billing follows the provider's published policy, per protocol, and
// nothing else: no model, key or client is special-cased.
//
// Anthropic (Messages API, stop_reason "refusal"): a refusal that ends the
// turn before any output is not billed unless its stop_details.category is
// one of the categories Anthropic names as billed. A refusal after output has
// started is billed normally (input plus the output streamed so far). Usage is
// still reported either way, and the request still counts against rate
// limits. A null category is documented as not billed; a category this table
// does not know yet is charged, because nothing says the provider waived it.
//
// Other protocols publish no such rule, so their refusals are charged like any
// other answer. The usage stays recorded as received in every case; only the
// charged credits change.

// ProtocolAnthropic is the Finish.Protocol value of the Anthropic Messages
// dialect.
const ProtocolAnthropic = "anthropic"

// anthropicFreeRefusal lists the pre-output refusal categories Anthropic does
// not bill. "" is the null category.
var anthropicFreeRefusal = map[string]bool{
	"":              true,
	"cyber":         true,
	"general_harms": true,
}

// RefusalWaived reports whether a refused request's credits are waived under
// its protocol's policy. outputTokens is the output the provider reported for
// the turn; any output means the refusal came mid-answer and is charged.
func RefusalWaived(protocol, category string, outputTokens int64) bool {
	switch protocol {
	case ProtocolAnthropic:
		return outputTokens <= 0 && anthropicFreeRefusal[category]
	default:
		return false
	}
}

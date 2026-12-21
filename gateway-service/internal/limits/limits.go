// Package limits describes rate limits: at most Amount of a Kind per calendar month.
package limits

type Kind int

const (
	Requests Kind = iota + 1
	Tokens
)

func (k Kind) String() string {
	switch k {
	case Requests:
		return "requests"
	case Tokens:
		return "tokens"
	}
	return "unknown"
}

// ParseKind maps the database value ("requests" / "tokens").
func ParseKind(s string) (Kind, bool) {
	switch s {
	case "requests":
		return Requests, true
	case "tokens":
		return Tokens, true
	}
	return 0, false
}

// Limit is a monthly budget.
type Limit struct {
	Kind   Kind
	Amount uint64
}

package autoupdate

// Refusal is a plain-words refusal of a policy input (plan 0021 D2 and D3). The action
// layer shows it as an invalid-input answer.
type Refusal struct{ Msg string }

func (r *Refusal) Error() string { return r.Msg }

func refusal(msg string) error { return &Refusal{Msg: msg} }

package hostjob

import (
	"strings"
	"testing"
)

// What host_job answers (plan 0062 D6, review 3).
func TestDecodeSent(t *testing.T) {
	for in, want := range map[string]Sent{
		`{"accepted":true}`:                      {Accepted: true},
		`{"state":"refused","reason":"level"}`:   {State: StateRefused, Reason: ReasonLevel},
		`{"state":"unreached"}`:                  {State: StateUnreached},
		`{"state":"unknown"}`:                    {State: StateUnknown},
		`{"state":"succeeded"}`:                  {State: StateSucceeded},
		`{"state":"failed","reason":"<b>x</b>"}`: {State: StateFailed},
	} {
		if got, err := DecodeSent([]byte(in)); err != nil || got != want {
			t.Errorf("%s: %+v %v", in, got, err)
		}
	}
	for _, in := range []string{``, `{}`, `{"state":"running"}`, `{"state":"done"}`, `{"accepted":true,"state":"refused"}`,
		`{"state":"refused","reason":"` + strings.Repeat("x", 8<<10) + `"}`, `[]`} {
		if got, err := DecodeSent([]byte(in)); err == nil {
			t.Errorf("%.60s: %+v", in, got)
		}
	}
}

// The data of a read is taken only by the decoder of the read that was asked for.
func TestDecodeReadReply(t *testing.T) {
	got, err := DecodeReadReply([]byte(`{"state":"succeeded","data":{"services":[{"name":"a.service"}],"lines":[{"text":"x"}]}}`), ReadServices)
	if err != nil || got.Services == nil || len(got.Services.Services) != 1 || got.Journal != nil || got.Settings != nil || got.Ping != nil {
		t.Errorf("%+v %v", got, err)
	}
	for read, data := range map[string]string{ReadJournal: `{"lines":[]}`, ReadSettings: `{}`, ReadPing: `{"version":"1.0.0"}`} {
		got, err := DecodeReadReply([]byte(`{"state":"succeeded","data":`+data+`}`), read)
		if err != nil || got.Journal == nil && got.Settings == nil && got.Ping == nil {
			t.Errorf("%s: %+v %v", read, got, err)
		}
	}
	// No data of a read that did not succeed.
	got, err = DecodeReadReply([]byte(`{"state":"failed","reason":"too_large","data":{"services":[]}}`), ReadServices)
	if err != nil || got.Services != nil || got.Reason != ReasonTooLarge {
		t.Errorf("%+v %v", got, err)
	}
	for _, c := range [][2]string{
		{`{"state":"succeeded","data":{}}`, JobUnitStop}, {`{"state":"succeeded","data":{}}`, ReadKeyUses}, {`{"state":"succeeded"}`, ReadServices},
		{`{"state":"succeeded","data":5}`, ReadServices}, {`{"state":"running"}`, ReadServices}, {`{}`, ReadServices},
		{`{"state":"succeeded","data":"` + strings.Repeat("x", MaxAnswerData+2048) + `"}`, ReadJournal},
	} {
		if got, err := DecodeReadReply([]byte(c[0]), c[1]); err == nil {
			t.Errorf("%.60s %s: %+v", c[0], c[1], got)
		}
	}
}

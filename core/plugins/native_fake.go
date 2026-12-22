package plugins

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// FakeNativeOpener is a NativeOpener for tests that loads nothing: the
// "library" file is JSON {"describe": {...}, "initFail": bool, "echoStderr":
// "...", "record": "<path>", "describeSleepMs": n, "recordEnv": bool,
// "source": "en", "translateWrongCount": bool, "translateError": "<code>", "translateUpper": bool,
// "models": {...}, "judgeError": "<code>", "judgeWrong": bool, "judgeSleepMs": n, "loadError": "<code>"}.
// initFail writes echoStderr and fails init; describe answers after
// describeSleepMs. translate answers "[<target>] <text>" per text from source
// (default "en"), in capitals with translateUpper (as a service may change a
// placeholder), one text short with translateWrongCount, or the error
// envelope translateError, quoting the texts; with record each request is appended to
// record + ".translate", and recordEnv adds the environment to configure's record.
// Methods: describe, configure (writes its request to record, if set),
// translate (echoes the texts, source "en"), fail (a rate_limited envelope),
// probe.sleep {"ms"} and probe.crash (writes echoStderr, exits 2); models.list
// (answers models), models.prepare (adds header X-Native: 1),
// models.load and models.judge (probability 0.9 for each question, a
// choice's last value, no answers with judgeWrong), each failing with its error code if set and,
// with record, appending its request to record + "." + method. login.status,
// login.start, login.cancel and login.logout answer login[method] (default {}),
// login.poll the next of loginPoll, the last one repeating; with record each
// appends its request to record + "." + method, as the models ones do.
// message.received appends its request to record + ".message.received",
// with "raw" (rawPath's contents) and "mode" (its permissions) added, then
// answers receivedResult (default {}) or the error envelope receivedError
// (retryable with receivedRetryable). message.junked and message.unjunked
// are recorded the same way (record + "." + method) and
// answer eventResult (default {}).
func FakeNativeOpener(stderr io.Writer) NativeOpener {
	return func(path string, hostABI uint32) (NativeCall, error) {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var spec struct {
			Describe        json.RawMessage            `json:"describe"`
			RestartDescribe json.RawMessage            `json:"restartDescribe"`
			DescribeSleepMs int                        `json:"describeSleepMs"`
			InitFail        bool                       `json:"initFail"`
			EchoStderr      string                     `json:"echoStderr"`
			Record          string                     `json:"record"`
			RecordEnv       bool                       `json:"recordEnv"`
			Source          string                     `json:"source"`
			WrongCount      bool                       `json:"translateWrongCount"`
			TranslateError  string                     `json:"translateError"`
			TranslateUpper  bool                       `json:"translateUpper"`
			Models          json.RawMessage            `json:"models"`
			JudgeError      string                     `json:"judgeError"`
			JudgeWrong      bool                       `json:"judgeWrong"`
			JudgeSleepMs    int                        `json:"judgeSleepMs"`
			LoadError       string                     `json:"loadError"`
			Login           map[string]json.RawMessage `json:"login"`
			LoginPoll       []json.RawMessage          `json:"loginPoll"`
			ReceivedError   string                     `json:"receivedError"`
			ReceivedRetry   bool                       `json:"receivedRetryable"`
			ReceivedResult  json.RawMessage            `json:"receivedResult"`
			EventResult     json.RawMessage            `json:"eventResult"`
		}
		if err := json.Unmarshal(b, &spec); err != nil {
			return nil, fmt.Errorf("fake library: %w", err)
		}
		if spec.Record != "" && spec.RestartDescribe != nil { // a later process describes itself otherwise
			starts := spec.Record + ".starts"
			if _, err := os.Stat(starts); err == nil {
				spec.Describe = spec.RestartDescribe
			}
			os.WriteFile(starts, []byte("started\n"), 0o600)
		}
		if spec.InitFail || hostABI != NativeABI {
			fmt.Fprintln(stderr, spec.EchoStderr)
			return nil, errors.New("incompatible ABI (fake init failed)")
		}
		ok := func(v any) []byte {
			b, _ := json.Marshal(map[string]any{"ok": true, "result": v})
			return b
		}
		fail := func(code string) []byte {
			return []byte(`{"ok":false,"error":{"code":"` + code + `","message":"` + code + `"}}`)
		}
		var polls atomic.Int64
		return func(method string, req []byte) ([]byte, error) {
			if spec.Record != "" && (strings.HasPrefix(method, "models.") || strings.HasPrefix(method, "login.")) {
				f, err := os.OpenFile(spec.Record+"."+method, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
				if err != nil {
					return nil, err
				}
				f.Write(append(append([]byte{}, req...), '\n'))
				f.Close()
			}
			switch method {
			case "message.received", "message.junked", "message.unjunked":
				if spec.Record != "" {
					var r map[string]any
					json.Unmarshal(req, &r)
					if p, _ := r["rawPath"].(string); p != "" {
						raw, err := os.ReadFile(p)
						if err != nil {
							return nil, err
						}
						fi, err := os.Stat(p)
						if err != nil {
							return nil, err
						}
						r["raw"], r["mode"] = string(raw), fi.Mode().Perm().String()
					}
					line, _ := json.Marshal(r)
					f, err := os.OpenFile(spec.Record+"."+method, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
					if err != nil {
						return nil, err
					}
					f.Write(append(line, '\n'))
					f.Close()
				}
				if method != "message.received" {
					if spec.EventResult != nil {
						return ok(spec.EventResult), nil
					}
					return ok(struct{}{}), nil
				}
				if spec.ReceivedError != "" {
					return []byte(`{"ok":false,"error":{"code":"` + spec.ReceivedError + `","message":"no","retryable":` + strconv.FormatBool(spec.ReceivedRetry) + `}}`), nil
				}
				if spec.ReceivedResult != nil {
					return ok(spec.ReceivedResult), nil
				}
				return ok(struct{}{}), nil
			case "login.status", "login.start", "login.cancel", "login.logout":
				if r, found := spec.Login[method]; found {
					return ok(r), nil
				}
				return ok(struct{}{}), nil
			case "login.poll":
				i := min(int(polls.Add(1))-1, len(spec.LoginPoll)-1)
				if i < 0 {
					return fail("internal"), nil
				}
				return ok(spec.LoginPoll[i]), nil
			case "models.list":
				return ok(spec.Models), nil
			case "models.prepare":
				var r map[string]any
				json.Unmarshal(req, &r)
				r["headers"].(map[string]any)["X-Native"] = "1"
				return ok(r), nil
			case "models.load":
				if spec.LoadError != "" {
					return fail(spec.LoadError), nil
				}
				return ok(struct{}{}), nil
			case "models.judge":
				time.Sleep(time.Duration(spec.JudgeSleepMs) * time.Millisecond)
				if spec.JudgeError != "" {
					return fail(spec.JudgeError), nil
				}
				var r struct {
					Questions []struct {
						Name, Type string
						Choices    []struct{ Value string }
					} `json:"questions"`
				}
				json.Unmarshal(req, &r)
				answers := []map[string]any{}
				for _, q := range r.Questions {
					switch {
					case spec.JudgeWrong:
					case q.Type == "choice" && len(q.Choices) > 0:
						answers = append(answers, map[string]any{"type": "choice", "name": q.Name, "choice": q.Choices[len(q.Choices)-1].Value})
					default:
						answers = append(answers, map[string]any{"type": "predicate", "name": q.Name, "probability": 0.9})
					}
				}
				return ok(map[string]any{"answers": answers}), nil
			case "describe":
				time.Sleep(time.Duration(spec.DescribeSleepMs) * time.Millisecond)
				return ok(spec.Describe), nil
			case "configure":
				// Strict as published libraries are: an unknown field fails the plugin's start.
				var d struct{ Capabilities []string }
				json.Unmarshal(spec.Describe, &d)
				var fields map[string]json.RawMessage
				json.Unmarshal(req, &fields)
				for f := range fields {
					if f != "config" && (f != "dataDir" || !slices.Contains(d.Capabilities, "login")) {
						return fail("invalid_request"), nil
					}
				}
				if spec.Record != "" {
					rec := req
					if spec.RecordEnv {
						var r map[string]any
						json.Unmarshal(req, &r)
						r["env"] = os.Environ()
						rec, _ = json.Marshal(r)
					}
					if err := os.WriteFile(spec.Record, rec, 0o600); err != nil {
						return nil, err
					}
				}
				return ok(struct{}{}), nil
			case "translate":
				if spec.Record != "" {
					f, err := os.OpenFile(spec.Record+".translate", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
					if err != nil {
						return nil, err
					}
					f.Write(append(append([]byte{}, req...), '\n'))
					f.Close()
				}
				var r struct {
					Texts  []string `json:"texts"`
					Target string   `json:"target"`
				}
				json.Unmarshal(req, &r)
				if spec.TranslateError != "" { // quoting what it was sent, as a service may
					msg, _ := json.Marshal("slow down: " + strings.Join(r.Texts, " "))
					return []byte(`{"ok":false,"error":{"code":"` + spec.TranslateError + `","message":` + string(msg) + `,"retryable":true}}`), nil
				}
				out := make([]string, 0, len(r.Texts))
				for _, t := range r.Texts {
					out = append(out, "["+r.Target+"] "+t)
					if spec.TranslateUpper {
						out[len(out)-1] = strings.ToUpper(out[len(out)-1])
					}
				}
				if spec.WrongCount && len(out) > 0 {
					out = out[1:]
				}
				return ok(map[string]any{"texts": out, "source": cmp.Or(spec.Source, "en")}), nil
			case "fail":
				return []byte(`{"ok":false,"error":{"code":"rate_limited","message":"slow down","retryable":true}}`), nil
			case "probe.sleep":
				var r struct {
					MS int `json:"ms"`
				}
				json.Unmarshal(req, &r)
				time.Sleep(time.Duration(r.MS) * time.Millisecond)
				return ok(struct{}{}), nil
			case "probe.spawn": // a helper process, its pid in record + ".helper"
				helper := exec.Command("sleep", "30")
				if err := helper.Start(); err != nil {
					return nil, err
				}
				os.WriteFile(spec.Record+".helper", []byte(strconv.Itoa(helper.Process.Pid)), 0o600)
				return ok(struct{}{}), nil
			case "probe.crash":
				fmt.Fprintln(stderr, spec.EchoStderr)
				os.Exit(2)
			}
			return []byte(`{"ok":false,"error":{"code":"invalid_request","message":"unknown method"}}`), nil
		}, nil
	}
}

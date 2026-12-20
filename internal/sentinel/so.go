package sentinel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"time"
)

// SolveSO runs the session-observer collector, dispatches synthetic user
// behavior events, then runs the snapshot program and returns the `so` value.
func SolveSO(requirementsToken, collectorDX, snapshotDX string) (string, error) {
	profile, err := parseTurnstileRequirementsProfile(requirementsToken)
	if err != nil {
		return "", err
	}
	s := &turnstileSolver{profile: profile, maxSteps: 500000, listeners: map[string][]any{}}
	s.regs = map[string]any{}
	s.window = s.buildWindow()
	s.installSOWindow()
	s.done = false
	s.resolved = ""
	s.rejected = ""
	s.stepCount = 0
	s.initRuntime()
	s.installVoidHandlers()
	s.setReg(turnstileKeyReg, requirementsToken)

	collectorQueue, err := decodeSOProgram(collectorDX, requirementsToken)
	if err != nil {
		return "", fmt.Errorf("so collector decode: %w", err)
	}
	s.setReg(turnstileQueueReg, collectorQueue)
	_ = s.runQueue()

	s.done = false
	s.resolved = ""
	s.rejected = ""
	s.dispatchSOBehavior()

	s.done = false
	s.resolved = ""
	s.rejected = ""
	snapshotQueue, err := decodeSOProgram(snapshotDX, requirementsToken)
	if err != nil {
		return "", fmt.Errorf("so snapshot decode: %w", err)
	}
	s.setReg(turnstileQueueReg, snapshotQueue)
	_ = s.runQueue()
	if s.rejected != "" {
		return "", errors.New(s.rejected)
	}
	if s.resolved == "" {
		return "", fmt.Errorf("so: vm unresolved after %d steps", s.stepCount)
	}
	return s.resolved, nil
}

func decodeSOProgram(dx, key string) ([]any, error) {
	decoded, err := latin1Base64Decode(dx)
	if err != nil {
		return nil, err
	}
	plain := xorString(decoded, key)
	var queue []any
	if err := json.Unmarshal([]byte(plain), &queue); err != nil {
		return nil, err
	}
	return queue, nil
}

func (s *turnstileSolver) installVoidHandlers() {
	noop := vmFunc(func(args ...any) (any, error) { return nil, nil })
	s.setReg(turnstileSuccessReg, vmFunc(func(args ...any) (any, error) {
		if !s.done {
			s.done = true
			var value any
			if len(args) > 0 {
				value = args[0]
			}
			s.resolved = latin1Base64Encode(s.jsToString(value))
		}
		return nil, nil
	}))
	s.setReg(turnstileErrorReg, vmFunc(func(args ...any) (any, error) {
		if !s.done {
			s.done = true
			var value any
			if len(args) > 0 {
				value = args[0]
			}
			s.rejected = latin1Base64Encode(s.jsToString(value))
		}
		return nil, nil
	}))
	s.setReg(turnstileCallbackReg, vmFunc(func(args ...any) (any, error) {
		if len(args) < 3 {
			return nil, nil
		}
		targetReg := args[0]
		returnReg := args[1]
		innerQueue, _ := args[2].([]any)
		mappedArgRegs := []any{}
		if len(args) >= 4 {
			if mapped, ok := args[2].([]any); ok {
				mappedArgRegs = mapped
			}
			if queueValue, ok := args[3].([]any); ok {
				innerQueue = queueValue
			}
		}
		s.setReg(targetReg, vmFunc(func(callArgs ...any) (any, error) {
			previousQueue := s.copyQueue()
			for i, regID := range mappedArgRegs {
				if i < len(callArgs) {
					s.setReg(regID, callArgs[i])
				} else {
					s.setReg(regID, nil)
				}
			}
			s.setReg(turnstileQueueReg, copyAnySlice(innerQueue))
			err := s.runQueue()
			s.setReg(turnstileQueueReg, previousQueue)
			if err != nil {
				return err.Error(), nil
			}
			return s.getReg(returnReg), nil
		}))
		return nil, nil
	}))
	_ = noop
}

func (s *turnstileSolver) installSOWindow() {
	s.window["addEventListener"] = vmFunc(func(args ...any) (any, error) {
		if len(args) >= 2 {
			eventType := s.jsToString(args[0])
			s.listeners[eventType] = append(s.listeners[eventType], args[1])
		}
		return nil, nil
	})
	s.window["removeEventListener"] = vmFunc(func(args ...any) (any, error) {
		return nil, nil
	})
	s.window["dispatchEvent"] = vmFunc(func(args ...any) (any, error) {
		s.dispatchSOEvent(args)
		return true, nil
	})
	width := 1920.0
	height := 1080.0
	if v, ok := s.window["innerWidth"].(float64); ok {
		width = v
	}
	if v, ok := s.window["innerHeight"].(float64); ok {
		height = v
	}
	s.window["__oai_so_sx0"] = float64(int(width / 4))
	s.window["__oai_so_sy0"] = float64(int(height / 4))
	s.window["__oai_so_lx"] = float64(int(width / 3))
	s.window["__oai_so_ly"] = float64(int(height / 3))
	s.window["__oai_so_owner"] = "__oai_so_owner"
}

func (s *turnstileSolver) dispatchSOEvent(args []any) {
	if len(args) == 0 {
		return
	}
	ev, ok := args[0].(map[string]any)
	if !ok {
		return
	}
	eventType := s.jsToString(ev["type"])
	handlers := append([]any{}, s.listeners[eventType]...)
	for _, h := range handlers {
		_, _ = s.callFn(h, ev)
	}
}

func (s *turnstileSolver) dispatchSOBehavior() {
	s.done = false
	rng := rand.New(rand.NewSource(time.Now().UnixNano()))
	rngRange := func(a, b int) int {
		span := b - a + 1
		if span < 1 {
			span = 1
		}
		return a + int(rng.Float64()*float64(span))
	}
	started := time.Now()
	perfNow := func() float64 {
		value := 0.0
		if perf, ok := s.window["performance"].(map[string]any); ok {
			if v, err := s.callFn(perf["now"]); err == nil {
				if n, ok := s.asNumber(v); ok {
					value = n
				}
			}
		}
		return value
	}
	pause := func(ms int) {
		time.Sleep(time.Duration(ms) * time.Millisecond)
	}
	emit := func(eventType string, extra map[string]any) {
		ev := map[string]any{
			"type":                     eventType,
			"bubbles":                  true,
			"cancelable":               true,
			"defaultPrevented":         false,
			"timeStamp":                perfNow(),
			"target":                   s.window,
			"currentTarget":            s.window,
			"preventDefault":           vmFunc(func(args ...any) (any, error) { return nil, nil }),
			"stopPropagation":          vmFunc(func(args ...any) (any, error) { return nil, nil }),
			"stopImmediatePropagation": vmFunc(func(args ...any) (any, error) { return nil, nil }),
		}
		for k, v := range extra {
			ev[k] = v
		}
		s.dispatchSOEvent([]any{ev})
	}

	moves := rngRange(12, 16)
	x := rngRange(260, 420)
	y := rngRange(180, 300)
	for i := 0; i < moves; i++ {
		dx := rngRange(5, 18)
		dy := rngRange(-4, 12)
		x += dx
		y += dy
		pause(rngRange(70, 145))
		emit("pointermove", map[string]any{
			"clientX": float64(x), "clientY": float64(y),
			"screenX": float64(x), "screenY": float64(y),
			"movementX": float64(dx), "movementY": float64(dy),
			"buttons": float64(0),
		})
	}
	pause(rngRange(90, 220))
	emit("click", map[string]any{
		"clientX": float64(x), "clientY": float64(y),
		"screenX": float64(x), "screenY": float64(y),
		"button": float64(0), "buttons": float64(0),
	})
	scrolls := rngRange(3, 4)
	for i := 0; i < scrolls; i++ {
		pause(rngRange(80, 180))
		current := 0.0
		if v, ok := s.window["scrollY"].(float64); ok {
			current = v
		}
		next := current + float64(rngRange(35, 120))
		s.window["scrollY"] = next
		s.window["pageYOffset"] = next
		emit("scroll", map[string]any{"scrollX": float64(0), "scrollY": next})
	}
	pause(rngRange(80, 160))
	emit("wheel", map[string]any{
		"deltaX": float64(0), "deltaY": float64(rngRange(70, 140)),
		"clientX": float64(x), "clientY": float64(y),
	})
	for _, key := range []string{"L", "u", "Tab"} {
		pause(rngRange(90, 210))
		code := "Tab"
		if key != "Tab" {
			code = "Key" + strings.ToUpper(key)
		}
		emit("keydown", map[string]any{
			"key": key, "code": code, "repeat": false,
			"altKey": false, "ctrlKey": false, "metaKey": false,
		})
	}
	if remaining := 4200 - time.Since(started).Milliseconds(); remaining > 0 {
		time.Sleep(time.Duration(remaining) * time.Millisecond)
	}
}

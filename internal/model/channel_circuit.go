package model

import "errors"

const (
	CircuitModeStandard = "standard"
	CircuitModeGentle   = "gentle"
	CircuitModeDirect   = "direct"
)

var ErrCircuitProtection = errors.New("invalid circuit_mode or max_rest_seconds")

// ResolveCircuitMode interprets old rows without rewriting backups or the database.
func (c Channel) ResolveCircuitMode() string {
	if c.CircuitMode != "" {
		return c.CircuitMode
	}
	if c.DisableCircuitBreaker {
		return CircuitModeDirect
	}
	return CircuitModeStandard
}

func (c *Channel) NormalizeCircuitProtection() error {
	mode := c.ResolveCircuitMode()
	switch mode {
	case CircuitModeStandard, CircuitModeGentle, CircuitModeDirect:
	default:
		return ErrCircuitProtection
	}
	switch c.MaxRestSeconds {
	case 0, 120, 300, 900:
	default:
		return ErrCircuitProtection
	}
	c.CircuitMode, c.DisableCircuitBreaker = mode, mode != CircuitModeStandard
	return nil
}

// A mode takes precedence when both generations of client fields are present.
func (c *Channel) ApplyCircuitProtection(req *ChannelUpdateRequest) error {
	if req.DisableCircuitBreaker != nil {
		c.CircuitMode, c.DisableCircuitBreaker = "", *req.DisableCircuitBreaker
	}
	if req.CircuitMode != nil {
		if *req.CircuitMode == "" {
			return ErrCircuitProtection
		}
		c.CircuitMode = *req.CircuitMode
	}
	if req.MaxRestSeconds != nil {
		c.MaxRestSeconds = *req.MaxRestSeconds
	}
	return c.NormalizeCircuitProtection()
}

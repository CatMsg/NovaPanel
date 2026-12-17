package config

import (
	"errors"
	"strconv"
)

// ValidateSessionMaxAge accepts minutes, including zero for the default lifetime.
func ValidateSessionMaxAge(value string) error {
	minutes, err := strconv.Atoi(value)
	if err != nil || minutes < 0 || minutes > int(^uint(0)>>1)/60 {
		return errors.New("sessionMaxAge must be a non-negative integer that fits in cookie seconds")
	}
	return nil
}

// A zero interval retains the subscription handler's default.
func ValidateSubUpdates(value string) error {
	hours, err := strconv.Atoi(value)
	if err != nil || hours < 0 {
		return errors.New("subUpdates must be a non-negative integer")
	}
	return nil
}

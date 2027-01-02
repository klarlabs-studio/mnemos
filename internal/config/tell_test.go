package config

import (
	"errors"
	"strconv"
	"sync"
	"testing"
)

// The library says what waits from as many goroutines as open a brain.
func TestTellFromManyGoroutines(_ *testing.T) {
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			Tell(errors.New("a file waits " + strconv.Itoa(i%4)))
		}()
	}
	wg.Wait()
}

/*
Copyright 2025 The KServe Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package mocks

import (
	"context"
	"fmt"
	"io"
	"sync"
	"testing"
)

// TestMockWriterAndReaderDoNotRace writes to an object while another goroutine
// reads it, the way the agent writes a download and the test suite reads it
// back. Run with -race: before the mock synchronised its object storage this
// test reported data races on the stored bytes and on the ObjectAttrs field.
//
// The reads are checked, not just attempted: every write publishes the whole
// buffer at once, so a reader has to see one value repeated and never a mix of
// two writes.
func TestMockWriterAndReaderDoNotRace(t *testing.T) {
	ctx := context.Background()
	client := NewMockClient()
	bkt := client.Bucket("b")
	if err := bkt.Create(ctx, "p", nil); err != nil {
		t.Fatal(err)
	}
	obj := bkt.Object("o")
	w := obj.NewWriter(ctx)

	const size = 512
	// Seed the object so a reader cannot fail on a missing object before the
	// first concurrent write lands.
	if _, err := w.Write(make([]byte, size)); err != nil {
		t.Fatal(err)
	}

	errs := make(chan error, 2)
	fail := func(err error) {
		select {
		case errs <- err:
		default:
		}
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		buf := make([]byte, size)
		for i := 1; i <= 5000; i++ {
			for j := range buf {
				buf[j] = byte(i)
			}
			if _, err := w.Write(buf); err != nil {
				fail(fmt.Errorf("write %d: %w", i, err))
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		out := make([]byte, size)
		for i := 0; i < 5000; i++ {
			r, err := obj.NewReader(ctx)
			if err != nil {
				fail(fmt.Errorf("reader %d: %w", i, err))
				return
			}
			_, err = io.ReadFull(r, out)
			_ = r.Close()
			if err != nil {
				fail(fmt.Errorf("read %d: %w", i, err))
				return
			}
			for j := 1; j < size; j++ {
				if out[j] != out[0] {
					fail(fmt.Errorf("read %d: torn content, byte %d is %d, want %d", i, j, out[j], out[0]))
					return
				}
			}
		}
	}()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

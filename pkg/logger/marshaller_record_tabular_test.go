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

package logger

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"github.com/parquet-go/parquet-go"
)

// timedRecord carries an occurrence time and a status code, the two fields the
// tabular formats used to drop.
func timedRecord() LogRequest {
	return LogRequest{
		ReqType:        "org.kubeflow.serving.inference.response",
		Id:             "abc",
		OccurrenceTime: time.Date(2026, 12, 17, 8, 30, 0, 0, time.UTC),
		StatusCode:     503,
	}
}

func postBatch(t *testing.T, handler http.Handler, batch []LogRequest) []byte {
	t.Helper()
	server := httptest.NewServer(handler)
	defer server.Close()

	body, err := json.Marshal(batch)
	if err != nil {
		t.Fatalf("marshal batch: %v", err)
	}

	resp, err := http.Post(server.URL+"/marshal", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post batch: %v", err)
	}
	defer resp.Body.Close()

	var out bytes.Buffer
	if _, err := out.ReadFrom(resp.Body); err != nil {
		t.Fatalf("read body: %v", err)
	}
	return out.Bytes()
}

func TestCSVMarshallerKeepsOccurrenceTimeAndStatusCode(t *testing.T) {
	g := NewGomegaWithT(t)

	records, err := csv.NewReader(bytes.NewReader(postBatch(t, NewCSVMarshallerHandler(), []LogRequest{timedRecord()}))).ReadAll()
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(records).To(HaveLen(2))

	columns := make(map[string]int, len(records[0]))
	for i, name := range records[0] {
		columns[name] = i
	}

	occurrenceIdx, ok := columns["occurrenceTime"]
	g.Expect(ok).To(BeTrue(), "csv header has no occurrenceTime column: %v", records[0])
	statusIdx, ok := columns["statusCode"]
	g.Expect(ok).To(BeTrue(), "csv header has no statusCode column: %v", records[0])

	g.Expect(records[1][occurrenceIdx]).To(Equal("2026-12-17T08:30:00Z"))
	g.Expect(records[1][statusIdx]).To(Equal("503"))
}

func TestParquetMarshallerCarriesOccurrenceTimeAndStatusCodeColumns(t *testing.T) {
	g := NewGomegaWithT(t)

	body := postBatch(t, NewParquetMarshallerHandler(), []LogRequest{timedRecord()})

	file, err := parquet.OpenFile(bytes.NewReader(body), int64(len(body)))
	g.Expect(err).ToNot(HaveOccurred())
	g.Expect(file.NumRows()).To(Equal(int64(1)))

	columns := make(map[string]parquet.Node, len(file.Schema().Fields()))
	for _, field := range file.Schema().Fields() {
		columns[field.Name()] = field
	}

	occurrence, ok := columns["occurrenceTime"]
	g.Expect(ok).To(BeTrue(), "parquet schema has no occurrenceTime column")
	g.Expect(occurrence.String()).To(ContainSubstring("STRING"))

	status, ok := columns["statusCode"]
	g.Expect(ok).To(BeTrue(), "parquet schema has no statusCode column")
	g.Expect(status.String()).To(ContainSubstring("INT"))
}

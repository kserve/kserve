/*
Copyright 2021 The KServe Authors.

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
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"testing"
	"time"

	"github.com/onsi/gomega"
	pkglogging "knative.dev/pkg/logging"
	logf "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/kserve/kserve/pkg/apis/serving/v1beta1"
	pkgtest "github.com/kserve/kserve/pkg/testing"
)

func TestLogger(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	responseChan := make(chan string)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		responseChan <- string(b)
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, false)

	oh.ServeHTTP(w, r)

	resp := w.Result()
	defer resp.Body.Close()
	b2, _ := io.ReadAll(resp.Body)
	g.Expect(b2).To(gomega.Equal(predictorResponse))
	// get logRequest
	<-responseChan
	// get logResponse
	<-responseChan
}

func TestLoggerWithMetadata(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	responseChan := make(chan string)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		responseChan <- string(b)
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// If this is request, check the metadata
		if req.Header["Ce-Type"][0] == "org.kubeflow.serving.inference.request" {
			metadata := map[string][]string{}

			_ = json.Unmarshal([]byte(req.Header["Ce-Metadata"][0]), &metadata)

			g.Expect(metadata["Foo"]).To(gomega.Equal([]string{"bar"}))

			g.Expect(metadata["Fizz"]).To(gomega.Equal([]string{"buzz"}))
		}
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	r.Header.Add("Foo", "bar")
	r.Header.Add("Fizz", "buzz")
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, []string{"Foo", "Fizz"}, "", nil, true, false)

	oh.ServeHTTP(w, r)

	resp := w.Result()
	defer resp.Body.Close()
	b2, _ := io.ReadAll(resp.Body)
	g.Expect(b2).To(gomega.Equal(predictorResponse))
	// get logRequest
	<-responseChan
	// get logResponse
	<-responseChan
}

// Tests that metadataHeaders match request headers whatever their case, like any HTTP header name
func TestLoggerMetadataHeadersIgnoreCase(t *testing.T) {
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	StartDispatcher(1, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)

	for _, configured := range []string{"X-Request-Id", "X-Request-ID", "x-request-id"} {
		t.Run(configured, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)

			metadataChan := make(chan string, 1)
			logSvc := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, req *http.Request) {
				metadataChan <- req.Header.Get("Ce-Metadata")
			}))
			defer logSvc.Close()
			logSvcUrl, err := url.Parse(logSvc.URL)
			g.Expect(err).ToNot(gomega.HaveOccurred())

			predictor := http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
				_, _ = rw.Write([]byte(`{"predictions":[1]}`))
			})
			oh := New(logSvcUrl, logSvcUrl, v1beta1.LogRequest, "mymodel", "default", "default",
				"default", predictor, []string{configured}, "", nil, true, false)

			r := httptest.NewRequest(http.MethodPost, "http://a", bytes.NewReader([]byte(`{"instances":[[0]]}`)))
			r.Header.Set("X-Request-ID", "abc")
			r.Header.Set("X-Other", "not configured")
			oh.ServeHTTP(httptest.NewRecorder(), r)

			g.Eventually(metadataChan, 5*time.Second).Should(gomega.Receive(gomega.MatchJSON(`{"X-Request-Id":["abc"]}`)))
		})
	}
}

func TestLoggerWithAnnotation(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	responseChan := make(chan string)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		responseChan <- string(b)
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// If this is request, check the metadata
		if req.Header["Ce-Type"][0] == "org.kubeflow.serving.inference.request" {
			annotations := map[string]string{}

			_ = json.Unmarshal([]byte(req.Header["Ce-Annotations"][0]), &annotations)

			g.Expect(annotations["Foo"]).To(gomega.Equal("Bar"))

			g.Expect(annotations["Fizz"]).To(gomega.Equal("Buzz"))
		}
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	r.Header.Add("Foo", "bar")
	r.Header.Add("Fizz", "buzz")
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", map[string]string{"Foo": "Bar", "Fizz": "Buzz"}, true, false)

	oh.ServeHTTP(w, r)

	resp := w.Result()
	defer resp.Body.Close()
	b2, _ := io.ReadAll(resp.Body)
	g.Expect(b2).To(gomega.Equal(predictorResponse))
	// get logRequest
	<-responseChan
	// get logResponse
	<-responseChan
}

func TestBadResponse(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := "BadRequest\n"

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Equal(predictorRequest))
		http.Error(rw, "BadRequest", http.StatusBadRequest)
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse("http://loggersvc")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(1, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, false)

	oh.ServeHTTP(w, r)
	g.Expect(w.Code).To(gomega.Equal(400))
	g.Expect(w.Body.String()).To(gomega.Equal(predictorResponse))
}

// TestLoggingResponseWriterWriteWithNilBuffer covers the actual
// behavior-changing half of the fix: loggingResponseWriter.Write must
// tolerate a nil responseBuffer (set by ServeHTTP when logMode ==
// LogRequest, since the response will never be logged) instead of
// unconditionally calling Write on it. Without the fix this panics with a
// nil pointer dereference.
func TestLoggingResponseWriterWriteWithNilBuffer(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	rr := httptest.NewRecorder()
	lrw := &loggingResponseWriter{ResponseWriter: rr, responseBuffer: nil, log: logf.Log.WithName("test")}

	n, err := lrw.Write([]byte("hello"))
	g.Expect(err).ToNot(gomega.HaveOccurred())
	g.Expect(n).To(gomega.Equal(5))
	g.Expect(rr.Body.String()).To(gomega.Equal("hello"))
}

// TestLoggerRequestOnlyDoesNotCaptureResponseBody covers the fix in
// ServeHTTP that skips buffering the response body entirely when
// logMode == LogRequest, since in that mode the response is never logged.
// It asserts both that: (1) no response LogRequest ever reaches the log
// service, and (2) the actual client still receives the full, unmodified
// response body -- i.e. skipping the capture doesn't affect the proxied
// response.
func TestLoggerRequestOnlyDoesNotCaptureResponseBody(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	// Every CloudEvent type the log sink receives is pushed here, so the
	// test can assert precisely which -- and how many -- events arrived,
	// rather than relying on a timing-based "nothing else showed up" guess.
	receivedTypes := make(chan string, 2)
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Equal(predictorRequest))
		receivedTypes <- req.Header.Get("Ce-Type")
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	defer logSvc.Close()

	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Equal(predictorRequest))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogRequest, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, false)

	oh.ServeHTTP(w, r)

	resp := w.Result()
	defer resp.Body.Close()
	b2, err := io.ReadAll(resp.Body)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	// The client must still receive the full response even though the
	// response body was never buffered for logging.
	g.Expect(b2).To(gomega.Equal(predictorResponse))

	// The request event must have reached the log service, and it must be
	// the only one -- no response event should ever arrive in this mode.
	var gotType string
	g.Eventually(receivedTypes).Should(gomega.Receive(&gotType))
	g.Expect(gotType).To(gomega.Equal(CEInferenceRequest))
	g.Consistently(receivedTypes, 200*time.Millisecond).ShouldNot(gomega.Receive())
}

func TestLoggerWithS3Store(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	responseChan := make(chan string)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		responseChan <- string(b)
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()

	r.Header.Add("Foo", "bar")

	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	path := "path/"
	params := map[string]string{
		"format": "json",
		"region": "us-west-2",
	}
	key := "/secrets/s3/credentials"
	spec := &v1beta1.StorageSpec{
		Path:       &path,
		Parameters: &params,
		StorageKey: &key,
	}
	store := NewMockStore(spec)

	StartDispatcher(5, LoggerWorkerQueueSize, store, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)

	logSvcUrl, err := url.Parse("s3://bucket")
	g.Expect(err).ToNot(gomega.HaveOccurred())

	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, []string{"Foo"}, "", map[string]string{"test-annotation": "test-value"}, true, false)

	oh.ServeHTTP(w, r)

	resp := w.Result()
	defer resp.Body.Close()

	// get logRequest
	req := <-store.ResponseChan
	g.Expect(req.ReqType).To(gomega.Equal(CEInferenceRequest))
	g.Expect(req.Metadata).ToNot(gomega.BeNil())
	g.Expect(req.Metadata).ToNot(gomega.BeEmpty())
	g.Expect(req.Metadata).To(gomega.HaveLen(1))
	g.Expect(req.Metadata["Foo"]).To(gomega.Equal([]string{"bar"}))
	g.Expect(req.Annotations).ToNot(gomega.BeNil())
	g.Expect(req.Annotations).ToNot(gomega.BeEmpty())
	g.Expect(req.Annotations).To(gomega.HaveLen(1))
	g.Expect(req.Annotations["test-annotation"]).To(gomega.Equal("test-value"))
	// get logResponse
	res := <-store.ResponseChan
	g.Expect(res.ReqType).To(gomega.Equal(CEInferenceResponse))
	g.Expect(res.Metadata).ToNot(gomega.BeNil())
	g.Expect(res.Metadata).ToNot(gomega.BeEmpty())
	g.Expect(res.Metadata).To(gomega.HaveLen(1))
	g.Expect(res.Metadata["Foo"]).To(gomega.Equal([]string{"bar"}))
	g.Expect(res.Annotations).ToNot(gomega.BeNil())
	g.Expect(res.Annotations).ToNot(gomega.BeEmpty())
	g.Expect(res.Annotations).To(gomega.HaveLen(1))
	g.Expect(res.Annotations["test-annotation"]).To(gomega.Equal("test-value"))
}

func TestLoggerCloudEventTimestamps(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"instances":[[4,5,6]]}`)

	type ceTimestamps struct {
		ceTime       time.Time
		recordedTime time.Time
	}
	reqTimestampChan := make(chan ceTimestamps, 1)
	resTimestampChan := make(chan ceTimestamps, 1)

	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())

		ceTime, err := time.Parse(time.RFC3339Nano, req.Header.Get("Ce-Time"))
		g.Expect(err).ToNot(gomega.HaveOccurred())
		recordedTime, err := time.Parse(time.RFC3339Nano, req.Header.Get("Ce-Recordedtime"))
		g.Expect(err).ToNot(gomega.HaveOccurred())

		// recordedtime (CE creation) should be >= time (occurrence)
		g.Expect(recordedTime.After(ceTime) || recordedTime.Equal(ceTime)).To(gomega.BeTrue())

		ts := ceTimestamps{ceTime: ceTime, recordedTime: recordedTime}
		if req.Header.Get("Ce-Type") == CEInferenceRequest {
			reqTimestampChan <- ts
		} else {
			resTimestampChan <- ts
		}
	}))
	defer logSvc.Close()

	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		g.Expect(b).To(gomega.Or(gomega.Equal(predictorRequest), gomega.Equal(predictorResponse)))
		_, err = rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, false)

	oh.ServeHTTP(w, r)

	reqTimestamps := <-reqTimestampChan
	resTimestamps := <-resTimestampChan

	// Response occurrence time should be >= request occurrence time
	g.Expect(resTimestamps.ceTime.After(reqTimestamps.ceTime) ||
		resTimestamps.ceTime.Equal(reqTimestamps.ceTime)).To(gomega.BeTrue())
}

func TestLoggerResponseContentType(t *testing.T) {
	const eventTimeout = 5 * time.Second
	cases := map[string]struct {
		responseContentType string
		expected            string
	}{
		"response content type differs from request": {
			responseContentType: "text/event-stream",
			expected:            "text/event-stream",
		},
		"response has no content type": {
			responseContentType: "",
			expected:            "application/json",
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := gomega.NewGomegaWithT(t)

			requestContentType := make(chan string, 1)
			responseContentType := make(chan string, 1)
			logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				_, err := io.ReadAll(req.Body)
				g.Expect(err).ToNot(gomega.HaveOccurred())
				if req.Header.Get("Ce-Type") == CEInferenceRequest {
					requestContentType <- req.Header.Get("Content-Type")
				} else {
					responseContentType <- req.Header.Get("Content-Type")
				}
				_, err = rw.Write([]byte(`ok`))
				g.Expect(err).ToNot(gomega.HaveOccurred())
			}))
			defer logSvc.Close()

			next := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
				if tc.responseContentType != "" {
					rw.Header().Set("Content-Type", tc.responseContentType)
				}
				rw.WriteHeader(http.StatusOK)
				_, err := rw.Write([]byte("data: {\"text\":\"hi\"}\n\n"))
				g.Expect(err).ToNot(gomega.HaveOccurred())
			})

			r := httptest.NewRequest(http.MethodPost, "http://a", bytes.NewReader([]byte(`{"instances":[[0,0,0]]}`)))
			r.Header.Set("Content-Type", "application/json")
			logger, _ := pkglogging.NewLogger("", "INFO")
			pkgtest.SetupTestLogger()
			logSvcUrl, err := url.Parse(logSvc.URL)
			g.Expect(err).ToNot(gomega.HaveOccurred())
			sourceUri, err := url.Parse("http://localhost:9081/")
			g.Expect(err).ToNot(gomega.HaveOccurred())

			StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
			oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
				"default", next, nil, "", nil, true, false)

			oh.ServeHTTP(&unsniffedResponseWriter{header: http.Header{}}, r)

			g.Eventually(requestContentType, eventTimeout).Should(gomega.Receive(gomega.Equal("application/json")), "request event")
			g.Eventually(responseContentType, eventTimeout).Should(gomega.Receive(gomega.Equal(tc.expected)), "response event")
		})
	}
}

// httptest.ResponseRecorder sniffs and sets Content-Type on Write, so it cannot leave the header empty.
type unsniffedResponseWriter struct {
	header http.Header
}

func (w *unsniffedResponseWriter) Header() http.Header         { return w.header }
func (w *unsniffedResponseWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *unsniffedResponseWriter) WriteHeader(int)             {}
func TestLoggerLogAllResponsesOffByDefault(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)

	eventTypes := make(chan string, 2)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		eventTypes <- req.Header.Get("Ce-Type")
		_, err := rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		http.Error(rw, "unprocessable", http.StatusUnprocessableEntity)
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, false)

	oh.ServeHTTP(w, r)
	g.Expect(w.Code).To(gomega.Equal(http.StatusUnprocessableEntity))

	g.Expect(<-eventTypes).To(gomega.Equal(CEInferenceRequest))
	// No response event is emitted for a non-OK status
	select {
	case unexpected := <-eventTypes:
		t.Fatalf("expected no further CloudEvent, got %q", unexpected)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestLoggerLogAllResponses(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)

	events := make(chan loggedEvent, 2)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		events <- loggedEvent{
			ceType:     req.Header.Get("Ce-Type"),
			statusCode: req.Header.Get("Ce-Statuscode"),
			body:       string(b),
		}
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	// Start a local HTTP server
	predictor := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		http.Error(rw, "unprocessable", http.StatusUnprocessableEntity)
	}))
	// Close the server when test finishes
	defer predictor.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())
	targetUri, err := url.Parse(predictor.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	httpProxy := httputil.NewSingleHostReverseProxy(targetUri)
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", httpProxy, nil, "", nil, true, true)

	oh.ServeHTTP(w, r)
	g.Expect(w.Code).To(gomega.Equal(http.StatusUnprocessableEntity))

	logged := collectEventsByType(t, events, 2)

	g.Expect(logged).To(gomega.HaveKey(CEInferenceRequest))
	g.Expect(logged).To(gomega.HaveKey(CEInferenceResponse))
	g.Expect(logged[CEInferenceResponse].statusCode).To(gomega.Equal("422"))
	g.Expect(logged[CEInferenceResponse].body).To(gomega.ContainSubstring("unprocessable"))
}

// A handler that only calls Write never calls WriteHeader, so net/http implies a 200.
func TestLoggerLogAllResponsesImplicitOK(t *testing.T) {
	g := gomega.NewGomegaWithT(t)

	predictorRequest := []byte(`{"instances":[[0,0,0]]}`)
	predictorResponse := []byte(`{"predictions":[1]}`)

	events := make(chan loggedEvent, 2)
	// Start a local HTTP server
	logSvc := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		b, err := io.ReadAll(req.Body)
		g.Expect(err).ToNot(gomega.HaveOccurred())
		events <- loggedEvent{
			ceType:     req.Header.Get("Ce-Type"),
			statusCode: req.Header.Get("Ce-Statuscode"),
			body:       string(b),
		}
		_, err = rw.Write([]byte(`ok`))
		g.Expect(err).ToNot(gomega.HaveOccurred())
	}))
	// Close the server when test finishes
	defer logSvc.Close()

	reader := bytes.NewReader(predictorRequest)
	r := httptest.NewRequest(http.MethodPost, "http://a", reader)
	w := httptest.NewRecorder()
	logger, _ := pkglogging.NewLogger("", "INFO")
	pkgtest.SetupTestLogger()
	logSvcUrl, err := url.Parse(logSvc.URL)
	g.Expect(err).ToNot(gomega.HaveOccurred())
	sourceUri, err := url.Parse("http://localhost:9081/")
	g.Expect(err).ToNot(gomega.HaveOccurred())

	StartDispatcher(5, LoggerWorkerQueueSize, &MockStore{}, &ImmediateBatch{}, logger)
	next := http.HandlerFunc(func(rw http.ResponseWriter, req *http.Request) {
		_, err := rw.Write(predictorResponse)
		g.Expect(err).ToNot(gomega.HaveOccurred())
	})
	oh := New(logSvcUrl, sourceUri, v1beta1.LogAll, "mymodel", "default", "default",
		"default", next, nil, "", nil, true, true)

	oh.ServeHTTP(w, r)
	g.Expect(w.Code).To(gomega.Equal(http.StatusOK))

	logged := collectEventsByType(t, events, 2)

	g.Expect(logged).To(gomega.HaveKey(CEInferenceRequest))
	g.Expect(logged).To(gomega.HaveKey(CEInferenceResponse))
	g.Expect(logged[CEInferenceResponse].statusCode).To(gomega.Equal("200"))
	g.Expect(logged[CEInferenceResponse].body).To(gomega.Equal(string(predictorResponse)))
}

type loggedEvent struct {
	ceType     string
	statusCode string
	body       string
}

// collectEventsByType reads n events and indexes them by CloudEvent type, because the
// dispatcher sends request and response events concurrently and their order is not guaranteed.
func collectEventsByType(t *testing.T, events <-chan loggedEvent, n int) map[string]loggedEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	logged := make(map[string]loggedEvent, n)
	for received := range n {
		select {
		case e := <-events:
			logged[e.ceType] = e
		case <-timeout:
			t.Fatalf("timed out after %d CloudEvents, expected %d", received, n)
		}
	}
	return logged
}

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
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"time"

	cloudevents "github.com/cloudevents/sdk-go/v2"
	cehttp "github.com/cloudevents/sdk-go/v2/protocol/http"
	"go.uber.org/zap"

	"github.com/kserve/kserve/pkg/constants"
)

const (
	CEInferenceRequest  = "org.kubeflow.serving.inference.request"
	CEInferenceResponse = "org.kubeflow.serving.inference.response"

	// cloud events extension attributes have to be lowercase alphanumeric
	// TODO: ideally request id would have its own header but make do with ce-id for now
	InferenceServiceAttr = "inferenceservicename"
	NamespaceAttr        = "namespace"
	ComponentAttr        = "component"
	MetadataAttr         = "metadata"
	// endpoint would be either default or canary
	EndpointAttr     = "endpoint"
	AnnotationAttr   = "annotations"
	RecordedTimeAttr = "recordedtime"
	StatusCodeAttr   = "statuscode"

	// LoggerWorkerQueueSize is the default WorkQueue capacity, used when
	// StartDispatcher is called with a non-positive queue size. Callers
	// (e.g. cmd/agent) can override it, such as via a flag.
	LoggerWorkerQueueSize = 100
	CloudEventsIdHeader   = "Ce-Id"
)

// caCertMountPath is where per-sink CA certificates are mounted. It is a
// variable so tests can point it at a temporary directory.
var caCertMountPath = constants.LoggerCaCertMountPath

// A buffered channel that we can send work requests on.
var WorkQueue = make(chan LogRequest, LoggerWorkerQueueSize)

// QueueLogRequest enqueues req without blocking the caller (the inference
// request path). If WorkQueue is full - e.g. because the log endpoint is
// slow or unavailable and workers can't keep up - the request is dropped
// rather than piling up unbounded memory or stalling inference traffic.
func QueueLogRequest(req LogRequest) error {
	select {
	case WorkQueue <- req:
		return nil
	default:
		EventsDroppedTotal.WithLabelValues(req.ReqType).Inc()
		return fmt.Errorf("logger work queue is full (capacity %d), dropping log request %s", cap(WorkQueue), req.Id)
	}
}

// NewWorker creates, and returns a new Worker object. Its only argument
// is a channel that the worker can add itself to whenever it is done its
// work.
func NewWorker(id int, workerQueue chan chan LogRequest, logger *zap.SugaredLogger) Worker {
	// Create, and return the worker.
	return Worker{
		Log:         logger,
		ID:          id,
		Work:        make(chan LogRequest),
		WorkerQueue: workerQueue,
		QuitChan:    make(chan bool),
	}
}

type Worker struct {
	Log         *zap.SugaredLogger
	ID          int
	Work        chan LogRequest
	WorkerQueue chan chan LogRequest
	QuitChan    chan bool
}

// failDelivery counts a delivery that failed, whether before anything was
// sent (building the event, loading the CA certificate) or while sending it,
// and returns err unchanged.
func failDelivery(reqType string, err error) error {
	EventsFailedTotal.WithLabelValues(reqType).Inc()
	return err
}

func (w *Worker) sendHttpCloudEvent(logReq LogRequest) error {
	t, err := cloudevents.NewHTTP(
		cloudevents.WithTarget(logReq.Url.String()),
	)
	if err != nil {
		return failDelivery(logReq.ReqType, fmt.Errorf("while creating http transport: %w", err))
	}

	if logReq.Url.Scheme == "https" {
		caCertFilePath := filepath.Join(caCertMountPath, logReq.CertName)
		caCertFile, err := os.ReadFile(filepath.Clean(caCertFilePath))
		// Do not fail if certificates not found, for backwards compatibility
		if err == nil {
			clientCertPool := x509.NewCertPool()
			if !clientCertPool.AppendCertsFromPEM(caCertFile) {
				return failDelivery(logReq.ReqType, errors.New("while parsing CA certificate"))
			}

			tlsTransport := &http.Transport{
				TLSClientConfig: &tls.Config{
					RootCAs:            clientCertPool,
					MinVersion:         tls.VersionTLS12,
					InsecureSkipVerify: logReq.TlsSkipVerify, // #nosec G402
				},
			}
			t.Client.Transport = tlsTransport
		} else {
			w.Log.Warnf("using https endpoint but could not find CA cert file %s", caCertFilePath)
		}
	}

	c, err := cloudevents.NewClient(t)
	if err != nil {
		return failDelivery(logReq.ReqType, fmt.Errorf("while creating new cloudevents client: %w", err))
	}
	event := cloudevents.NewEvent(cloudevents.VersionV1)
	event.SetID(logReq.Id)
	event.SetType(logReq.ReqType)
	event.SetTime(logReq.OccurrenceTime)
	event.SetExtension(RecordedTimeAttr, time.Now())

	event.SetExtension(InferenceServiceAttr, logReq.InferenceService)
	event.SetExtension(NamespaceAttr, logReq.Namespace)
	event.SetExtension(ComponentAttr, logReq.Component)
	event.SetExtension(EndpointAttr, logReq.Endpoint)

	encodedMetadata, err := json.Marshal(logReq.Metadata)
	if err != nil {
		return failDelivery(logReq.ReqType, fmt.Errorf("could not encode metadata as json: %w", err))
	}
	event.SetExtension(MetadataAttr, string(encodedMetadata))

	if len(logReq.Annotations) > 0 {
		bits, err := json.Marshal(logReq.Annotations)
		if err != nil {
			w.Log.Errorf("failed to marshal annotations: %w", err)
		} else {
			event.SetExtension(AnnotationAttr, string(bits))
		}
	}

	if logReq.StatusCode != 0 {
		event.SetExtension(StatusCodeAttr, logReq.StatusCode)
	}

	event.SetSource(logReq.SourceUri.String())
	if err := event.SetData(logReq.ContentType, *logReq.Bytes); err != nil {
		return failDelivery(logReq.ReqType, fmt.Errorf("while setting cloudevents data: %w", err))
	}
	ceCtx := cloudevents.WithEncodingBinary(context.Background())
	sendStart := time.Now()
	res := c.Send(ceCtx, event)
	DeliveryDuration.WithLabelValues(logReq.ReqType).Observe(time.Since(sendStart).Seconds())
	if cloudevents.IsUndelivered(res) {
		return failDelivery(logReq.ReqType, fmt.Errorf("while sending event: %w", res))
	} else {
		var httpResult *cehttp.Result
		if cloudevents.ResultAs(res, &httpResult) {
			var err error
			// Knative's broker ingress (the log sink in every real deployment
			// of this) responds 202 Accepted, not 200 -- treat the whole 2xx
			// range as success, not just an exact match on 200.
			if httpResult.StatusCode < 200 || httpResult.StatusCode >= 300 {
				err = fmt.Errorf(httpResult.Format, httpResult.Args...)
				EventsFailedTotal.WithLabelValues(logReq.ReqType).Inc()
			} else {
				EventsSentTotal.WithLabelValues(logReq.ReqType).Inc()
			}
			w.Log.Infof("Sent with status code %d, error: %v", httpResult.StatusCode, err)
		} else {
			EventsFailedTotal.WithLabelValues(logReq.ReqType).Inc()
			w.Log.Infof("Send did not return an HTTP response: %s", res)
		}
	}
	return nil
}

// Start begins the worker goroutine. Workers handle HTTP CloudEvents delivery.
// Blob storage is handled by the dispatcher's batch pipeline.
func (w *Worker) Start() {
	go func() {
		for {
			// Add ourselves into the worker queue.
			w.WorkerQueue <- w.Work

			select {
			case work := <-w.Work:
				w.Log.Infof("Received work request %d, url: %s, requestId: %s", w.ID, work.Url.String(), work.Id)

				if err := w.sendHttpCloudEvent(work); err != nil {
					w.Log.Error(err, "Failed to send cloud event, url: %s", work.Url.String())
				}

			case <-w.QuitChan:
				w.Log.Infof("worker %d stopping\n", w.ID)
				return
			}
		}
	}()
}

// Stop tells the worker to stop listening for work requests.
//
// Note that the worker will only stop *after* it has finished its work.
func (w *Worker) Stop() {
	go func() {
		w.QuitChan <- true
	}()
}

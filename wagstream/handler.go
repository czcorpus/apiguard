// Copyright 2025 Tomas Machalek <tomas.machalek@gmail.com>
// Copyright 2025 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2025 Department of Linguistics,
//                Faculty of Arts, Charles University
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package wagstream

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/czcorpus/apiguard/interop"
	"github.com/czcorpus/apiguard/wagstream/tileconf"
	loader "github.com/czcorpus/apiguard/wagstream/tileconf"

	"github.com/czcorpus/cnc-gokit/uniresp"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

const (
	esAPIWriterChanBufferSize = 40
	respPingInterval          = time.Second * 5
)

type Actions struct {
	apiRoutes  http.Handler
	streams    *streams
	confLoader wagConfLoader
	conf       StreamingConf
}

type wagConfLoader interface {
	GetConf(id string) ([]byte, error)
}

func (actions *Actions) writeStreamingError(ctx *gin.Context, tileID, queryIdx int, sErr streamingError) {
	// We use status 200 here deliberately as we don't want to trigger
	// the error handler.
	ctx.String(
		http.StatusOK,
		fmt.Sprintf("event: DataTile-%d.%d\ndata: %s\n\n", tileID, queryIdx, sErr.toJSON()),
	)
}

func (actions *Actions) setStreamHeaders(ctx *gin.Context) {
	ctx.Writer.Header().Set("Cache-Control", "no-cache")
	ctx.Writer.Header().Set("Connection", "keep-alive")
	ctx.Writer.Header().Set("Content-Type", "text/event-stream")
	ctx.Writer.Header().Set("Transfer-Encoding", "chunked")
	// The following one is super-important; otherwise Nginx's buffering
	// may interfere with how individual events are sent and the output
	// may pause in the middle of already available event data.
	ctx.Writer.Header().Set("X-Accel-Buffering", "no")
}

// writeStreamFailure reports an error of the whole stream and closes it.
// We deliberately respond with a regular event stream (and status 200) as
// EventSource clients are not able to read a response body of a failed
// request.
func (actions *Actions) writeStreamFailure(ctx *gin.Context, sErr streamingError) {
	actions.setStreamHeaders(ctx)
	ctx.String(
		http.StatusOK,
		fmt.Sprintf("event: %s\ndata: %s\n\nevent: close\ndata: \n\n", streamErrorEvent, sErr.toJSON()),
	)
	ctx.Writer.Flush()
}

func (actions *Actions) CreateStream(ctx *gin.Context) {
	var args StreamRequestJSON

	if err := ctx.BindJSON(&args); err != nil {
		uniresp.RespondWithErrorJSON(ctx, err, http.StatusInternalServerError)
		return
	}
	args.ApplyDefaults()
	if actions.conf.APIReporting.HeaderName != "" {
		args.apiReportingKey = ctx.GetHeader(actions.conf.APIReporting.HeaderName)
	}
	id := actions.streams.Add(&args)
	ctx.Status(http.StatusCreated)
	uniresp.WriteJSONResponse(ctx.Writer, map[string]string{"id": id})
}

func (actions *Actions) emptyResponse(req *http.Request) []byte {
	if req.Header.Get("content-type") == "application/json" {
		return []byte("null")
	}
	return []byte{}
}

// StartStream handles the "open wstream" request which is basically a list
// of requests to individual APIs configured in APIGuard. It creates
// an EventSource stream and returns data as they arrive from those
// APIs.
func (actions *Actions) StartStream(ctx *gin.Context) {
	streamID := ctx.Param("id")
	args := actions.streams.Get(streamID)
	if args == nil {
		actions.writeStreamFailure(
			ctx,
			streamingError{
				Error: fmt.Sprintf("stream %s not found", streamID),
				Code:  http.StatusNotFound,
			},
		)
		return
	}

	actions.setStreamHeaders(ctx)

	// Internal (backend) requests are bound to the client's request so once
	// the client disconnects (e.g. the user leaves the page), the requests
	// are cancelled and backends do not process data nobody waits for.
	// Note: we cannot use ctx.Done() as gin.Context provides the request
	// context only with engine.ContextWithFallback enabled.
	reqCtx := ctx.Request.Context()

	responseCh := make(chan any, len(args.Requests)*2)
	var wg sync.WaitGroup

	ticker := time.NewTicker(respPingInterval)
	go func() {
		for c := range ticker.C {
			responseCh <- &PingResp{TS: c}
		}
	}()

	// WaG may intentionally (if two or more tiles require the same data) produce requests
	// which just read data from other tiles. For that matter, we need to group the tiles.
	groupedRequests := make(groupedRequests)
	for _, reqData := range args.Requests {
		groupedRequests.register(reqData)
	}

	log.Debug().Any("groups", groupedRequests).Msg("created grouped wstream requests")

	for reqData, tiles := range groupedRequests.valIter {
		wg.Add(1)
		go func(rd request) {
			var bodyReader io.Reader
			if len(rd.Body) > 0 {
				bodyBuff := new(bytes.Buffer)
				bodyBuff.Write([]byte(rd.Body))
				bodyReader = bodyBuff
			}
			log.Debug().Str("url", rd.URL).Str("method", rd.Method).Msg("registering wstream backend request")
			req, err := http.NewRequestWithContext(reqCtx, rd.Method, rd.URL, bodyReader)
			if err != nil {
				log.Error().Err(err).Str("url", rd.URL).Msg("failed to create wstream backend request")
				responseCh <- &StreamingReadyResp{
					TileID:   tiles[0].TileID,
					QueryIdx: tiles[0].QueryIdx,
					Source:   rd.URL,
					Data: streamingError{
						Error: fmt.Sprintf("failed to create backend request: %s", err),
						Code:  http.StatusInternalServerError,
					}.toJSON(),
					Status: http.StatusInternalServerError,
				}
				wg.Done()
				return
			}
			req.RemoteAddr = ctx.RemoteIP()
			req.Header.Add("content-type", rd.ContentType)
			if actions.conf.APIReporting.HeaderName != "" && args.apiReportingKey != "" {
				req.Header.Add(actions.conf.APIReporting.HeaderName, args.apiReportingKey)
			}
			for _, ck := range ctx.Request.Cookies() {
				req.AddCookie(ck)
			}

			if rd.URL == "" { // this for situations where WaG needs an empty response
				responseCh <- &StreamingReadyResp{
					TileID:   tiles[0].TileID,
					QueryIdx: tiles[0].QueryIdx,
					Source:   rd.URL,
					Data:     actions.emptyResponse(req),
					Status:   http.StatusOK,
				}
				wg.Done()

			} else if rd.IsEventSource {
				apiWriter := NewESAPIWriter(esAPIWriterChanBufferSize)
				// Important note: the writer's channel must be closed
				// once the handler is done (see apiWriter.Close() below).
				// Without that, the main data stream would never finish!
				go func() {
					for resp := range apiWriter.Responses() {
						responseCh <- &RawStreamingReadyResp{
							TileID:   tiles[0].TileID,
							QueryIdx: tiles[0].QueryIdx,
							Data:     resp,
							Status:   apiWriter.statusCode,
						}
					}
					wg.Done()
				}()
				req.Header.Add(interop.TileIdHeader, strconv.Itoa(tiles[0].TileID))
				req.Header.Add(interop.QueryIdxHeader, strconv.Itoa(tiles[0].QueryIdx))
				actions.apiRoutes.ServeHTTP(apiWriter, req)
				// ServeHTTP returns only after the handler (incl. possible
				// panic recovery) is done, so no more writes can happen now
				apiWriter.Close()

			} else {
				apiWriter := NewAPIWriter()
				req.Header.Add(interop.TileIdHeader, strconv.Itoa(tiles[0].TileID))
				req.Header.Add(interop.QueryIdxHeader, strconv.Itoa(tiles[0].QueryIdx))
				actions.apiRoutes.ServeHTTP(apiWriter, req)
				var data []byte
				if isErrorStatus(apiWriter.StatusCode()) {
					// errors are always passed as JSON (no matter what
					// the original format or required encoding is)
					sErr := normalizeErrorResponse(apiWriter.StatusCode(), apiWriter.GetRawBytes())
					sErr.logEvent().
						Str("url", rd.URL).
						Int("status", sErr.Code).
						Str("error", sErr.Error).
						Msg("streaming backend error")
					data = sErr.toJSON()

				} else if rd.Base64EncodeResult {
					data = apiWriter.GetAsBase64()

				} else {
					data = apiWriter.GetRawBytes()
				}
				responseCh <- &StreamingReadyResp{
					TileID:   tiles[0].TileID,
					QueryIdx: tiles[0].QueryIdx,
					Source:   rd.URL,
					Data:     data,
					Status:   apiWriter.StatusCode(),
				}
				wg.Done()
			}
		}(*reqData)

	}

	go func() {
		wg.Wait()
		ticker.Stop()
		close(responseCh)
	}()

	// we report at most one error per tile and query as an error response
	// of an EventSource-producing service may come in multiple chunks
	failedESTiles := make(map[reqIdent]bool)

	for {
		select {
		case response, ok := <-responseCh:
			if !ok {
				ctx.String(
					http.StatusOK,
					"event: close\ndata: \n\n",
				)
				ctx.Writer.Flush()
				return
			}
			switch tResponse := response.(type) {
			case *StreamingReadyResp:
				eventData := string(tResponse.Data)
				_, err := ctx.Writer.WriteString(
					fmt.Sprintf(
						"event: DataTile-%d.%d\ndata: %s\n\n", tResponse.TileID, tResponse.QueryIdx, eventData),
				)
				if err != nil {
					// not much we can do here
					log.Error().Err(err).Msg("failed to write EventSource data")
					return
				}

				ctx.Writer.Flush()
			case *RawStreamingReadyResp:
				if tResponse.Status >= 200 && tResponse.Status < 300 {
					ctx.Writer.WriteHeader(http.StatusOK)
					_, err := ctx.Writer.Write(tResponse.Data)
					if err != nil {
						actions.writeStreamingError(
							ctx,
							tResponse.TileID,
							tResponse.QueryIdx,
							streamingError{Error: err.Error(), Code: http.StatusInternalServerError},
						)
						ctx.Writer.Flush()
						return
					}

				} else {
					tileIdent := reqIdent{TileID: tResponse.TileID, QueryIdx: tResponse.QueryIdx}
					if failedESTiles[tileIdent] {
						continue
					}
					failedESTiles[tileIdent] = true
					sErr := normalizeErrorResponse(tResponse.Status, tResponse.Data)
					sErr.logEvent().
						Int("tileId", tResponse.TileID).
						Int("status", sErr.Code).
						Str("error", sErr.Error).
						Msg("streaming backend error")
					actions.writeStreamingError(
						ctx,
						tResponse.TileID,
						tResponse.QueryIdx,
						sErr,
					)
					ctx.Writer.Flush()
				}
			case *PingResp:
				_, err := fmt.Fprintf(ctx.Writer, "data: %d\n\n", tResponse.TS.Unix())
				if err != nil {
					// not much we can do here
					log.Error().Err(err).Msg("failed to write EventSource data")
					return
				}
				ctx.Writer.Flush()

			}
		case <-reqCtx.Done():
			ctx.String(
				http.StatusOK,
				"event: close\ndata: \n\n",
			)
			ctx.Writer.Flush()
			return
		}
	}
}

func (actions *Actions) TileConf(ctx *gin.Context) {
	data, err := actions.confLoader.GetConf(ctx.Param("id"))
	if err == tileconf.ErrNotFound {
		uniresp.RespondWithErrorJSON(ctx, err, http.StatusNotFound)
		return

	} else if err != nil {
		uniresp.RespondWithErrorJSON(ctx, err, http.StatusInternalServerError)
		return
	}
	uniresp.WriteRawJSONResponse(ctx.Writer, data)
}

func NewActions(
	ctx context.Context,
	apiRoutes http.Handler,
	wagTilesConfDir string,
	conf StreamingConf,
) (*Actions, error) {
	var confLoader wagConfLoader
	if wagTilesConfDir != "" {
		var err error
		confLoader, err = loader.NewJSONFiles(ctx, wagTilesConfDir)
		if err != nil {
			return nil, fmt.Errorf("failed to create wagstream actions: %w", err)
		}

	} else {
		log.Warn().Msg("no wagTilesConfDir specified - APIGuard will not serve as WaG tile configuration provider")
		confLoader = &loader.Null{}
	}

	a := &Actions{
		apiRoutes:  apiRoutes,
		streams:    newStreams(),
		confLoader: confLoader,
		conf:       conf,
	}
	tc := time.NewTicker(5 * time.Minute)
	go func() {
		for {
			select {
			case <-tc.C:
				a.streams.cleanup()
			case <-ctx.Done():
				tc.Stop()
			}
		}
	}()
	return a, nil
}

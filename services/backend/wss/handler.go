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

package wss

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/czcorpus/apiguard/common"
	"github.com/czcorpus/apiguard/globctx"
	"github.com/czcorpus/apiguard/guard"
	"github.com/czcorpus/apiguard/interop"
	"github.com/czcorpus/apiguard/proxy"
	"github.com/czcorpus/apiguard/proxy/cache"
	"github.com/czcorpus/apiguard/reporting"
	"github.com/czcorpus/apiguard/services/cnc"

	"github.com/bytedance/sonic"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog/log"
)

//

type WSServerProxy struct {
	*cnc.Proxy
	httpEngine http.Handler
	conf       *cnc.ProxyConf
}

func (wssProxy *WSServerProxy) CollocationsTT(ctx *gin.Context) {
	var userID, humanID common.UserID
	var cached, firstPartyAPICall bool
	var statusCode int
	t0 := time.Now().In(wssProxy.GlobalCtx().TimezoneLocation)

	// we must prepare request's body for repeated reading
	var err error
	ctx.Request.Body, err = proxy.NewReReader(ctx.Request.Body)
	if err != nil {
		http.Error(ctx.Writer, "Failed to process tt-collocations args", http.StatusBadRequest)
		return
	}

	defer wssProxy.LogRequest(ctx, &humanID, &firstPartyAPICall, &cached, t0)

	rawReq1Body, err := io.ReadAll(ctx.Request.Body)
	if err != nil {
		http.Error(ctx.Writer, "Failed to process tt-collocations args", http.StatusBadRequest)
		return
	}
	var args ttCollsFreqsArgs
	if err := sonic.Unmarshal(rawReq1Body, &args); err != nil {
		http.Error(ctx.Writer, "Failed to process tt-collocations args", http.StatusBadRequest)
		return
	}

	if !strings.HasPrefix(ctx.Request.URL.Path, wssProxy.EnvironConf().ServicePath) {
		log.Error().Msgf("failed to get merge freqs - invalid path detected")
		http.Error(ctx.Writer, "Invalid path detected", http.StatusInternalServerError)
		return
	}
	reqProps, ok := wssProxy.AuthorizeRequestOrRespondErr(ctx)
	if !ok {
		return
	}

	humanID, err = wssProxy.Guard().DetermineTrueUserID(ctx.Request)
	if err != nil {
		log.Error().Err(err).Msg("failed to extract human user ID information")
		http.Error(ctx.Writer, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if humanID == common.InvalidUserID {
		humanID = reqProps.ClientID
	}

	clientID := common.ClientID{
		IP: ctx.RemoteIP(),
		ID: humanID,
	}

	if err := guard.RestrictResponseTime(
		ctx.Writer, ctx.Request, wssProxy.EnvironConf().ReadTimeoutSecs, wssProxy.Guard(), clientID,
	); err != nil {
		return
	}

	if err := wssProxy.ProcessReqHeaders(
		ctx, humanID, userID, &firstPartyAPICall,
	); err != nil {
		log.Error().Err(reqProps.Error).Msgf("failed to get tt-collocations - cookie mapping")
		http.Error(
			ctx.Writer,
			err.Error(),
			http.StatusInternalServerError,
		)
		return
	}

	rt0 := time.Now().In(wssProxy.GlobalCtx().TimezoneLocation)

	// the sub-requests processing is a bit complicated here as we want
	// to cache finished data at once (and not the particular responses)

	// For this endpoint/action we cache the whole request
	// (i.e. all sub-requests in a single shot). This requires
	// more low-level access to cache functions.
	cacheApplCookies := make([]string, 0, 2)
	if wssProxy.conf.CachingPerSession {
		cacheApplCookies = append(
			cacheApplCookies,
			wssProxy.EnvironConf().CNCAuthCookie,
			wssProxy.conf.FrontendSessionCookieName,
		)
	}
	// options must be used for both read and write
	cachingOpts := []func(*cache.CacheEntryOptions){
		cache.CachingWithCookies(cacheApplCookies),
		cache.CachingWithCacheablePOST(),
		cache.CachingWithCacheControl(!wssProxy.EnvironConf().IsStreamingMode),
	}
	respProc := wssProxy.FromCache(ctx.Request, cachingOpts...)

	// TODO this is debatable:
	// here we write empty data so the stream handler
	// which has already written `event: ....`,
	// fills in data for "data: ..." and then we continue
	// writing true data with both "event" and "data" from here.
	//
	// This solution requires a client to know how to handle the {} response
	// (maybe we should use null here)
	if wssProxy.EnvironConf().IsStreamingMode {
		_, err = fmt.Fprint(ctx.Writer, "{}\n\n")
		if err != nil {
			log.Error().Err(err).Msg("failed to write SSE response")
		}
	}

	if respProc.IsCacheHit() {
		cached = true
		respProc.WriteResponse(ctx.Writer)

	} else {
		cached = false
		data := streamResponse{
			Parts: make(map[string]collResponse),
		}
		toCache := new(bytes.Buffer)
		sseEvent := ""
		if wssProxy.EnvironConf().IsStreamingMode {
			sseEvent = fmt.Sprintf(" DataTile-%d.%d", args.TileID, 0)
		}
		// In the streaming mode, we have already started writing the response
		// so the HTTP status cannot be changed and errors must be written
		// as stream events.
		respondErr := func(msg string, status int) {
			if !wssProxy.EnvironConf().IsStreamingMode {
				http.Error(ctx.Writer, msg, status)
				return
			}
			if err := interop.WriteStreamingError(
				ctx.Writer, fmt.Sprintf("DataTile-%d.%d", args.TileID, 0), msg, status,
			); err != nil {
				log.Error().Err(err).Msg("failed to write EventSource error")
			}
		}

		for _, textType := range args.TextTypes {
			req := *ctx.Request
			var reqURL *url.URL
			if args.PoS != "" {
				reqURL = wssProxy.BackendURL.JoinPath(
					wssProxy.EnvironConf().ServicePath, "dataset", args.Dataset, "collocations", args.Word, args.PoS)

			} else {
				reqURL = wssProxy.BackendURL.JoinPath(
					wssProxy.EnvironConf().ServicePath, "dataset", args.Dataset, "collocations", args.Word)
			}
			urlArgs := make(url.Values)
			urlArgs.Add("tt", textType)
			urlArgs.Add("limit", strconv.Itoa(args.Limit))
			reqURL.RawQuery = urlArgs.Encode()
			req.Body = ctx.Request.Body
			req.URL = reqURL
			req.Method = "GET"
			resp := wssProxy.HandleRequest(&req, reqProps, false)

			if resp.Error() != nil {
				proxy.LogBackendError(resp.Error()).Msgf("failed to to get partial tt-colls %s", reqURL.String())
				respondErr(
					fmt.Sprintf("failed to get partial tt-colls: %s", resp.Error()),
					proxy.ErrorStatus(resp.Error()),
				)
				return
			}

			body, err := resp.ExportResponse()
			if err != nil {
				respondErr(
					fmt.Sprintf("failed to get partial tt-colls: %s", err),
					http.StatusInternalServerError,
				)
				return
			}
			var ttCollPart collResponse
			if err := sonic.Unmarshal(body, &ttCollPart); err != nil {
				respondErr(
					fmt.Sprintf("failed to get partial tt-colls: %s", err),
					http.StatusInternalServerError,
				)
				return
			}
			data.Parts[textType] = ttCollPart
			if data.Error == "" && ttCollPart.Error != "" {
				data.Error = ttCollPart.Error
			}

			jsonData, err := json.Marshal(data)
			if err != nil {
				log.Error().Err(err).Msg("failed to prepare EventSource data")
				return
			}

			output := fmt.Sprintf("event:%s\ndata: %s\n\n", sseEvent, jsonData)
			_, err = ctx.Writer.WriteString(output)
			toCache.WriteString(output)
			if err != nil {
				// not much we can do here
				log.Error().Err(err).Msg("failed to write EventSource data")
				return
			}
		}
		wssProxy.ToCache(
			ctx.Request,
			cache.CacheEntry{
				Status: http.StatusOK,
				Data:   toCache.Bytes(),
				Headers: http.Header{
					"Content-Type": []string{"text/event-stream"},
				},
			},
			cachingOpts...,
		)

	}

	wssProxy.MonitoringWrite(&reporting.ProxyProcReport{
		DateTime: time.Now().In(wssProxy.GlobalCtx().TimezoneLocation),
		ProcTime: time.Since(rt0).Seconds(),
		Status:   statusCode,
		Service:  wssProxy.EnvironConf().ServiceKey,
		IsCached: cached,
	})
}

func NewWSServerProxy(
	globalCtx *globctx.Context,
	conf *cnc.ProxyConf,
	gConf *cnc.EnvironConf,
	guard guard.ServiceGuard,
	httpEngine http.Handler,
	reqCounter chan<- guard.RequestInfo,
) (*WSServerProxy, error) {
	proxy, err := cnc.NewProxy(globalCtx, conf, gConf, guard, reqCounter)
	if err != nil {
		return nil, fmt.Errorf("failed to create MQuery proxy: %w", err)
	}
	return &WSServerProxy{
		Proxy:      proxy,
		httpEngine: httpEngine,
		conf:       conf,
	}, nil
}

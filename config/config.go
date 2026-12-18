// Copyright 2022 Tomas Machalek <tomas.machalek@gmail.com>
// Copyright 2022 Martin Zimandl <martin.zimandl@gmail.com>
// Copyright 2022 Department of Linguistics,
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

package config

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"time"

	"github.com/czcorpus/apiguard/botwatch"
	"github.com/czcorpus/apiguard/cnc"
	"github.com/czcorpus/apiguard/monitoring"
	"github.com/czcorpus/apiguard/proxy"
	"github.com/czcorpus/apiguard/reporting"
	"github.com/czcorpus/apiguard/session"
	"github.com/czcorpus/apiguard/telemetry"
	"github.com/czcorpus/apiguard/wagstream"
	"github.com/czcorpus/klogproc-core/save/elastic"

	"github.com/czcorpus/cnc-gokit/fs"
	"github.com/czcorpus/cnc-gokit/logging"
	"github.com/rs/zerolog/log"
)

const (
	DfltServerReadTimeoutSecs                = 10
	DfltServerWriteTimeoutSecs               = 30
	DftlServerPort                           = 8080
	DfltServerHost                           = "localhost"
	DfltBanSecs                              = 3600
	DfltTimeZone                             = "Europe/Prague"
	DfltProxyReqTimeoutSecs                  = 60
	DfltIdleConnTimeoutSecs                  = 10
	DfltSessionValType                       = session.SessionTypeCNC
	OperationModeProxy         OperationMode = "proxy"
	OperationModeStreaming     OperationMode = "streaming"
)

type GeneralServiceConf struct {
	Type    string          `json:"type"`
	LogPath string          `json:"logPath"`
	Conf    json.RawMessage `json:"conf"`
}

// DfltCNCPortalLoginURL is the CNC portal login action used
// when cncAuth.portalLoginUrl is not configured
const DfltCNCPortalLoginURL = "https://www.korpus.cz/login"

type CNCAuthConf struct {
	SessionCookieName string `json:"sessionCookieName"`

	// PortalLoginURL is the CNC portal login action used by the login
	// action of CNC services and for reauthentication with a service
	// token (default: DfltCNCPortalLoginURL)
	PortalLoginURL string `json:"portalLoginUrl"`
}

// GetPortalLoginURL returns the configured CNC portal login URL
// or the default one
func (c CNCAuthConf) GetPortalLoginURL() string {
	if c.PortalLoginURL == "" {
		return DfltCNCPortalLoginURL
	}
	return c.PortalLoginURL
}

type OperationMode string

func (om OperationMode) Validate() error {
	if om != OperationModeProxy && om != OperationModeStreaming {
		return fmt.Errorf("unknown operation mode %s (supported: proxy, streaming)", om)
	}
	return nil
}

/*
func (services *servicesSection) validate() error {
	if services.Kontext != nil {

	}
	if services.Treq != nil {
		if services.Treq.FrontendURL == "" {
			return errors.New("missing frontendUrl configuration for Treq")
		}
		if services.Treq.BackendURL == "" {
			return errors.New("missing backendUrl configuration for Treq")
		}
		if services.Treq.SessionValType == "" {
			log.Warn().Msgf(
				"missing services.treq.sessionValType, setting %s", DfltSessionValType)
			services.Treq.SessionValType = DfltSessionValType
		}
		if err := services.Treq.SessionValType.Validate(); err != nil {
			return fmt.Errorf("invalid value of treq.sessionValType: %w", err)
		}
		if services.Treq.ReqTimeoutSecs == 0 {
			services.Treq.ReqTimeoutSecs = DfltProxyReqTimeoutSecs
			log.Warn().Msgf("missing services.treq.reqTimeoutSecs, setting %d", DfltProxyReqTimeoutSecs)
		}
		if services.Treq.IdleConnTimeoutSecs == 0 {
			services.Treq.IdleConnTimeoutSecs = DfltIdleConnTimeoutSecs
			log.Warn().Msgf("missing services.treq.idleConnTimeoutSecs, setting %d", DfltIdleConnTimeoutSecs)
		}
	}
	if services.KWords != nil {
		if services.KWords.FrontendURL == "" {
			return errors.New("missing frontendUrl configuration for KWords")
		}
		if services.KWords.BackendURL == "" {
			return errors.New("missing backendUrl configuration for KWords")
		}
		if services.KWords.ReqTimeoutSecs == 0 {
			services.KWords.ReqTimeoutSecs = DfltProxyReqTimeoutSecs
			log.Warn().Msgf("missing services.kwords.reqTimeoutSecs, setting %d", DfltProxyReqTimeoutSecs)
		}
		if services.KWords.IdleConnTimeoutSecs == 0 {
			services.KWords.IdleConnTimeoutSecs = DfltIdleConnTimeoutSecs
			log.Warn().Msgf("missing services.kwords.idleConnTimeoutSecs, setting %d", DfltIdleConnTimeoutSecs)
		}
	}
	return nil
}
*/

type Configuration struct {
	apiAllowedClientsCache []net.IPNet
	ServerHost             string                  `json:"serverHost"`
	ServerPort             int                     `json:"serverPort"`
	ServerReadTimeoutSecs  int                     `json:"serverReadTimeoutSecs"`
	ServerWriteTimeoutSecs int                     `json:"serverWriteTimeoutSecs"`
	TimeZone               string                  `json:"timeZone"`
	PublicRoutesURL        string                  `json:"publicRoutesUrl"`
	OperationMode          OperationMode           `json:"operationMode"`
	Streaming              wagstream.StreamingConf `json:"streaming"`
	WagTilesConfDir        string                  `json:"wagTilesConfDir"`

	// APIAllowedClients is a list of IP/CIDR addresses allowed to access the API.
	// Mostly, we should stick here with our internal network.
	APIAllowedClients      []string                 `json:"apiAllowedClients"`
	Botwatch               botwatch.Conf            `json:"botwatch"`
	Telemetry              *telemetry.Conf          `json:"telemetry"`
	Services               []GeneralServiceConf     `json:"services"`
	Cache                  *proxy.CacheConf         `json:"cache"`
	Reporting              *reporting.Conf          `json:"reporting"`
	Logging                logging.LoggingConf      `json:"logging"`
	Monitoring             *monitoring.LimitingConf `json:"monitoring"`
	IPBanTTLSecs           int                      `json:"IpBanTtlSecs"`
	CNCDB                  *cnc.Conf                `json:"cncDb"`
	Mail                   *monitoring.MailConf     `json:"mail"`
	CNCAuth                CNCAuthConf              `json:"cncAuth"`
	Auth                   *AuthConf                `json:"auth"`
	IgnoreStoredState      bool                     `json:"-"`
	SkipStoredStateOnError bool                     `json:"-"`

	ESArchive *elastic.ConnectionConf `json:"esArchive"`
}

func (c *Configuration) loadAPIAllowlist() error {
	c.apiAllowedClientsCache = make([]net.IPNet, 0, len(c.APIAllowedClients))
	for _, a := range c.APIAllowedClients {
		_, net, err := net.ParseCIDR(a)
		if err != nil {
			return fmt.Errorf("failed to parse allowlist element %s: %w", a, err)
		}
		c.apiAllowedClientsCache = append(c.apiAllowedClientsCache, *net)
	}
	return nil
}

func (c *Configuration) IPAllowedForAPI(ip net.IP) bool {
	if c.apiAllowedClientsCache == nil {
		if err := c.loadAPIAllowlist(); err != nil {
			panic(err)
		}
	}
	if ip == nil {
		return false
	}
	if len(c.apiAllowedClientsCache) == 0 {
		return true
	}
	for _, netw := range c.apiAllowedClientsCache {
		if netw.Contains(ip) {
			return true
		}
	}
	return false
}

func (c *Configuration) Validate() error {
	if err := c.loadAPIAllowlist(); err != nil {
		return err
	}
	if err := c.Botwatch.Validate("botwatch"); err != nil {
		return err
	}
	if c.Telemetry != nil {
		if err := c.Telemetry.Validate("telemetry"); err != nil {
			return err
		}
	}
	if c.CNCDB != nil {
		if err := c.CNCDB.Validate("cncDb"); err != nil {
			return err
		}
	}
	if _, err := time.LoadLocation(c.TimeZone); err != nil {
		return err
	}
	if err := c.Monitoring.ValidateAndDefaults(); err != nil {
		return err
	}
	if err := c.Reporting.ValidateAndDefaults(); err != nil {
		return err
	}
	if err := c.OperationMode.Validate(); err != nil {
		return err
	}
	if c.WagTilesConfDir != "" {
		isDir, err := fs.IsDir(c.WagTilesConfDir)
		if err != nil {
			return fmt.Errorf("failed to test wagTilesConfDir %s: %w", c.WagTilesConfDir, err)
		}
		if !isDir {
			return fmt.Errorf("wagTilesConfDir %s is not a directory", c.WagTilesConfDir)
		}
	}
	if err := c.Streaming.APIReporting.ValidateAndDefaults(); err != nil {
		return err
	}

	return nil
}

func (c *Configuration) TimezoneLocation() *time.Location {
	// we can ignore the error here as we always call c.Validate()
	// first (which also tries to load the location and report possible
	// error)
	loc, _ := time.LoadLocation(c.TimeZone)
	return loc
}

func LoadConfig(path string) *Configuration {
	if path == "" {
		log.Fatal().Msg("Cannot load config - path not specified")
	}
	rawData, err := os.ReadFile(path)
	if err != nil {
		log.Fatal().Err(err).Msg("Cannot load config")
	}
	var conf Configuration
	err = json.Unmarshal(rawData, &conf)
	if err != nil {
		log.Fatal().Err(err).Msg("Cannot load config")
	}
	return &conf
}

type AuthConf struct {
	TokenHeaderName string   `json:"TokenHeaderName"`
	Tokens          []string `json:"tokens"`
	// KnownProxies lists IP addresses of reverse proxies in front of Apiguard.
	// Requests originating from these IPs are always subject to auth token
	// checks, even if the IP matches listenAddress.
	KnownProxies []string `json:"knownProxies"`
	// LocalNetworks lists CIDR ranges (e.g. "192.168.1.0/24") whose traffic
	// is considered local and exempt from auth token checks, provided the
	// source IP is not also listed in trustedProxies. If empty, only the
	// exact listenAddress is treated as local.
	LocalNetworks []string `json:"localNetworks"`
}

func (ac *AuthConf) IsDefined() bool {
	return ac.TokenHeaderName != "" && len(ac.Tokens) > 0
}

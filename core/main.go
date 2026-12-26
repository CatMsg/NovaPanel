package core

import (
	"context"
	"sync"

	"github.com/CatMsg/NovaPanel/logger"

	sb "github.com/sagernet/sing-box"
	"github.com/sagernet/sing-box/adapter"
	_ "github.com/sagernet/sing-box/experimental/clashapi"
	_ "github.com/sagernet/sing-box/experimental/v2rayapi"
	"github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	_ "github.com/sagernet/sing-box/transport/v2rayquic"
	"github.com/sagernet/sing/service"
)

var (
	globalCtx             context.Context
	inbound_manager       adapter.InboundManager
	outbound_manager      adapter.OutboundManager
	service_manager       adapter.ServiceManager
	endpoint_manager      adapter.EndpointManager
	router                adapter.Router
	dns_transport_manager adapter.DNSTransportManager
	dns_options           *option.DNSOptions
	factory               log.Factory
	outboundManagerMu     sync.RWMutex
	routeDiagnosticMu     sync.RWMutex
	routeDiagnostic       routeDiagnosticRuntime
)

type Core struct {
	isRunning bool
	instance  *Box
}

func NewCore() *Core {
	globalCtx = newConfigContext()
	return &Core{
		isRunning: false,
		instance:  nil,
	}
}

func newConfigContext() context.Context {
	return sb.Context(context.Background(), InboundRegistry(), OutboundRegistry(), EndpointRegistry(), DNSTransportRegistry(), ServiceRegistry(), CertificateProviderRegistry())
}

func (c *Core) GetCtx() context.Context {
	return globalCtx
}

func (c *Core) GetInstance() *Box {
	return c.instance
}

func (c *Core) Start(sbConfig []byte) error {
	var opt option.Options
	err := opt.UnmarshalJSONContext(globalCtx, sbConfig)
	if err != nil {
		logger.Error("Unmarshal config err:", err.Error())
		return err
	}

	c.instance, err = NewBox(Options{
		Context: globalCtx,
		Options: opt,
	})
	if err != nil {
		return err
	}

	err = c.instance.Start()
	if err != nil {
		_ = c.instance.Close()
		c.instance = nil
		return err
	}

	globalCtx = service.ContextWith(globalCtx, c)
	inbound_manager = service.FromContext[adapter.InboundManager](globalCtx)
	outboundManagerMu.Lock()
	outbound_manager = service.FromContext[adapter.OutboundManager](globalCtx)
	outboundManagerMu.Unlock()
	service_manager = service.FromContext[adapter.ServiceManager](globalCtx)
	endpoint_manager = service.FromContext[adapter.EndpointManager](globalCtx)
	router = service.FromContext[adapter.Router](globalCtx)
	dns_transport_manager = c.instance.dnsTransport
	dns_options = opt.DNS
	routeDiagnosticMu.Lock()
	routeDiagnostic = routeDiagnosticRuntime{
		router:              router,
		dnsTransportManager: dns_transport_manager,
		dnsOptions:          dns_options,
		context:             globalCtx,
	}
	routeDiagnosticMu.Unlock()

	c.isRunning = true
	return nil
}

// ValidateConfig parses a complete sing-box configuration without changing the
// running instance. Runtime references are validated separately by the service
// layer because some of them are only resolved when sing-box starts.
func (c *Core) ValidateConfig(sbConfig []byte) error {
	return ValidateConfig(sbConfig)
}

// ValidateConfig parses a config using the registered protocol options without
// creating or changing a running core instance.
func ValidateConfig(sbConfig []byte) error {
	ctx := globalCtx
	if ctx == nil {
		ctx = newConfigContext()
	}
	var opt option.Options
	if err := opt.UnmarshalJSONContext(ctx, sbConfig); err != nil {
		return err
	}
	return validateParameterizedTargets(&opt)
}

func (c *Core) Stop() error {
	c.isRunning = false
	outboundManagerMu.Lock()
	defer outboundManagerMu.Unlock()
	routeDiagnosticMu.Lock()
	routeDiagnostic = routeDiagnosticRuntime{}
	routeDiagnosticMu.Unlock()
	if c.instance == nil {
		outbound_manager = nil
		dns_transport_manager = nil
		dns_options = nil
		return nil
	}
	err := c.instance.Close()
	c.instance = nil
	outbound_manager = nil
	dns_transport_manager = nil
	dns_options = nil
	return err
}

func (c *Core) IsRunning() bool {
	return c.isRunning
}

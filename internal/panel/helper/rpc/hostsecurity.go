package rpc

import (
	"context"

	"meow/internal/core/hostsecurity"
)

type SSHArgs struct {
	Port        int    `json:"port" validate:"required,min=1,max=65535"`
	Password    *bool  `json:"password" validate:"required"`
	Interactive *bool  `json:"interactive" validate:"required"`
	RootLogin   string `json:"root_login" validate:"required,oneof=no prohibit-password yes forced-commands-only"`
	MaxTries    int    `json:"max_tries" validate:"required,min=1,max=20"`
	Grace       int    `json:"grace" validate:"required,min=5,max=600"`
}

type NFTArgs struct {
	Ports []int `json:"ports" validate:"max=32,dive,min=1,max=65535"`
}

type SecurityFinishArgs struct {
	ID       string `json:"id" validate:"required,len=24,hexadecimal"`
	Decision string `json:"decision" validate:"required,oneof=confirm cancel"`
}

type ClamAVScanArgs struct {
	Domain string `json:"domain" validate:"omitempty,domain"`
}

func (c *Client) SecuritySSH(ctx context.Context) (hostsecurity.SSHStatus, error) {
	return callResult[hostsecurity.SSHStatus](ctx, c, ActionSecuritySSH, struct{}{})
}

func (c *Client) StageSSH(ctx context.Context, args SSHArgs) (hostsecurity.Pending, error) {
	return callResult[hostsecurity.Pending](ctx, c, ActionSecuritySSHStage, args)
}

func (c *Client) SecurityNFT(ctx context.Context) (hostsecurity.NFTStatus, error) {
	return callResult[hostsecurity.NFTStatus](ctx, c, ActionSecurityNFT, struct{}{})
}

func (c *Client) StageNFT(ctx context.Context, args NFTArgs) (hostsecurity.Pending, error) {
	return callResult[hostsecurity.Pending](ctx, c, ActionSecurityNFTStage, args)
}

func (c *Client) FinishSecurity(ctx context.Context, args SecurityFinishArgs) error {
	return c.Call(ctx, ActionSecurityFinish, args, nil)
}

func (c *Client) SecurityProbes(ctx context.Context) (hostsecurity.Probes, error) {
	return callResult[hostsecurity.Probes](ctx, c, ActionSecurityProbes, struct{}{})
}

func (c *Client) SetSecurityProbes(ctx context.Context, args hostsecurity.Probes) (hostsecurity.Probes, error) {
	return callResult[hostsecurity.Probes](ctx, c, ActionSecurityProbesSet, args)
}

func (c *Client) ClamAV(ctx context.Context) (hostsecurity.ClamAVStatus, error) {
	return callResult[hostsecurity.ClamAVStatus](ctx, c, ActionClamAV, struct{}{})
}

func (c *Client) ConfigureClamAV(ctx context.Context, args hostsecurity.ClamAVConfig) (hostsecurity.ClamAVStatus, error) {
	return callResult[hostsecurity.ClamAVStatus](ctx, c, ActionClamAVConfigure, args)
}

func (c *Client) InstallClamAV(ctx context.Context) error {
	return c.Call(ctx, ActionClamAVInstall, struct{}{}, nil)
}

func (c *Client) StartClamAVScan(ctx context.Context, args ClamAVScanArgs) error {
	return c.Call(ctx, ActionClamAVScan, args, nil)
}

func (c *Client) StartClamAVUpdate(ctx context.Context) error {
	return c.Call(ctx, ActionClamAVUpdate, struct{}{}, nil)
}

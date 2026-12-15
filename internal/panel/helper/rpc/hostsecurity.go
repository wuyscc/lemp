package rpc

import (
	"context"
	"regexp"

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

type ClamAVJobResult struct {
	ToolStatusResult
	Reports []hostsecurity.ClamAVReportSummary `json:"reports,omitempty"`
}

type ClamAVReportArgs struct {
	ID     string `json:"id"`
	Offset int    `json:"offset,omitempty"`
}

var clamAVReportID = regexp.MustCompile(`^[0-9a-f]{64}$`)

func ValidClamAVReportID(id string) bool { return clamAVReportID.MatchString(id) }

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

func (c *Client) InstallClamAV(ctx context.Context) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionClamAVInstall, struct{}{})
}

func (c *Client) StartClamAVScan(ctx context.Context, args ClamAVScanArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionClamAVScan, args)
}

func (c *Client) StartClamAVUpdate(ctx context.Context) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionClamAVUpdate, struct{}{})
}

func (c *Client) ClamAVJob(ctx context.Context, args ToolStatusArgs) (ClamAVJobResult, error) {
	return callResult[ClamAVJobResult](ctx, c, ActionClamAVJob, args)
}

func (c *Client) ClamAVReport(ctx context.Context, args ClamAVReportArgs) (hostsecurity.ClamAVFindingPage, error) {
	return callResult[hostsecurity.ClamAVFindingPage](ctx, c, ActionClamAVReport, args)
}

package rpc

import (
	"context"

	"meow/internal/core/hostsecurity"
)

type ClamAVJobResult struct {
	ToolStatusResult
	Reports []hostsecurity.ClamAVReportSummary `json:"reports,omitempty"`
}

func (c *Client) SecuritySSH(ctx context.Context) (hostsecurity.SSHStatus, error) {
	return callResult[hostsecurity.SSHStatus](ctx, c, ActionSecuritySSH, struct{}{})
}

func (c *Client) StageSSH(ctx context.Context, args hostsecurity.SSHArgs) (hostsecurity.Pending, error) {
	return callResult[hostsecurity.Pending](ctx, c, ActionSecuritySSHStage, args)
}

func (c *Client) SecurityNFT(ctx context.Context) (hostsecurity.NFTStatus, error) {
	return callResult[hostsecurity.NFTStatus](ctx, c, ActionSecurityNFT, struct{}{})
}

func (c *Client) StageNFT(ctx context.Context, args hostsecurity.NFTArgs) (hostsecurity.Pending, error) {
	return callResult[hostsecurity.Pending](ctx, c, ActionSecurityNFTStage, args)
}

func (c *Client) FinishSecurity(ctx context.Context, args hostsecurity.FinishArgs) error {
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

func (c *Client) StartClamAVScan(ctx context.Context, args hostsecurity.ClamAVScanArgs) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionClamAVScan, args)
}

func (c *Client) StartClamAVUpdate(ctx context.Context) (ToolRunResult, error) {
	return callResult[ToolRunResult](ctx, c, ActionClamAVUpdate, struct{}{})
}

func (c *Client) ClamAVJob(ctx context.Context, args ToolStatusArgs) (ClamAVJobResult, error) {
	return callResult[ClamAVJobResult](ctx, c, ActionClamAVJob, args)
}

func (c *Client) ClamAVReport(ctx context.Context, args hostsecurity.ClamAVReportArgs) (hostsecurity.ClamAVFindingPage, error) {
	return callResult[hostsecurity.ClamAVFindingPage](ctx, c, ActionClamAVReport, args)
}

func (c *Client) ProbeMonitor(ctx context.Context, args hostsecurity.ProbeMonitorQuery) (hostsecurity.ProbeMonitorStatus, error) {
	return callResult[hostsecurity.ProbeMonitorStatus](ctx, c, ActionProbeMonitor, args)
}

func (c *Client) ConfigureProbeMonitor(ctx context.Context, args hostsecurity.ProbeMonitorConfig) (hostsecurity.ProbeMonitorStatus, error) {
	return callResult[hostsecurity.ProbeMonitorStatus](ctx, c, ActionProbeMonitorSet, args)
}

func (c *Client) HandleProbeFinding(ctx context.Context, args hostsecurity.ProbeFindingAction) (hostsecurity.ProbeMonitorStatus, error) {
	return callResult[hostsecurity.ProbeMonitorStatus](ctx, c, ActionProbeMonitorAction, args)
}

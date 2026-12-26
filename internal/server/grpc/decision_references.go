package grpc

import (
	"context"
	"errors"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"go.klarlabs.de/mnemos/internal/domain"
	"go.klarlabs.de/mnemos/internal/govwrite"
	mnemosv1 "go.klarlabs.de/mnemos/proto/gen/mnemos/v1"
)

// referenceStatus tells a reference the caller has to correct from a failure
// here.
func referenceStatus(what string, err error) error {
	switch {
	case errors.Is(err, domain.ErrDecisionNotFound):
		return status.Error(codes.NotFound, "decision not found")
	case errors.Is(err, domain.ErrReferenceNotFound):
		return status.Error(codes.NotFound, err.Error())
	case domain.IsReferenceInputError(err):
		return status.Errorf(codes.InvalidArgument, "%s: %v", what, err)
	default:
		return status.Errorf(codes.Internal, "%s: %v", what, err)
	}
}

// LinkDecision links a decision to the work it belongs to (ADR 0051).
func (s *Server) LinkDecision(ctx context.Context, req *mnemosv1.LinkDecisionRequest) (*mnemosv1.LinkDecisionResponse, error) {
	if err := s.requireScope(ctx, domain.ScopeClaimsWrite); err != nil {
		return nil, err
	}
	if len(req.GetReferences()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "references is empty")
	}
	if err := govwrite.LinkByForm(ctx, s.writerFor(ctx), req.GetId(), req.GetReferences()); err != nil {
		return nil, referenceStatus("link decision", err)
	}
	d, err := s.GetDecision(ctx, &mnemosv1.GetDecisionRequest{Id: req.GetId()})
	return &mnemosv1.LinkDecisionResponse{Decision: d}, err
}

// UnlinkDecision takes a reference away; the history keeps it.
func (s *Server) UnlinkDecision(ctx context.Context, req *mnemosv1.UnlinkDecisionRequest) (*mnemosv1.UnlinkDecisionResponse, error) {
	if err := s.requireScope(ctx, domain.ScopeClaimsWrite); err != nil {
		return nil, err
	}
	if err := govwrite.UnlinkByForm(ctx, s.writerFor(ctx), req.GetId(), req.GetReference()); err != nil {
		return nil, referenceStatus("unlink decision", err)
	}
	d, err := s.GetDecision(ctx, &mnemosv1.GetDecisionRequest{Id: req.GetId()})
	return &mnemosv1.UnlinkDecisionResponse{Decision: d}, err
}

package grpc

import (
	"go.uber.org/fx"

	auditv1 "github.com/webitel/webitel-audit/gen/go/audit/v1"
	grpcserver "github.com/webitel/webitel-audit/infra/server/grpc"
)

var Module = fx.Module("grpc_handler",
	fx.Provide(NewScorecardServer, NewRatingServer, NewPlanServer),
	fx.Invoke(func(s *grpcserver.Server, scorecards *ScorecardServer, ratings *RatingServer, plans *PlanServer) {
		auditv1.RegisterScorecardServiceServer(s, scorecards)
		auditv1.RegisterRatingServiceServer(s, ratings)
		auditv1.RegisterPlanServiceServer(s, plans)
	}),
)

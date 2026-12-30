package mcp

import (
	"context"
	"encoding/json/jsontext"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/stokaro/taskline/internal/transport/local/ipc"
)

func identityTool(name, method, title, description string) tool {
	args := changeArgs()
	args["member_id"] = nonEmpty(uuidString())
	args["member_revision"] = integerArg(1)
	args["member_plan"] = described(str(), "The member's identity_plan from tasks_get, if present.")
	required := []string{"id", "expected_revision", "member_id", "member_revision"}
	if method == ipc.MethodTasksMerge {
		args["keep_canonical"] = described(schema{"type": "boolean", "const": true}, "Confirm the first task's values and alerts.")
		required = append(required, "keep_canonical")
	}
	return tool{
		def: &mcpsdk.Tool{
			Name: name, Title: title, Description: description + " Read both tasks with tasks_get before applying this decision.",
			InputSchema:  input(args, required...),
			OutputSchema: mutationSchema(), Annotations: changeAnnotations(),
		},
		methods: []string{method},
		run: func(ctx context.Context, b *bridge, args jsontext.Value) (any, error) {
			var in struct {
				changeInput
				MemberID       string      `json:"member_id"`
				MemberRevision wholeNumber `json:"member_revision"`
				MemberPlan     string      `json:"member_plan"`
				KeepCanonical  bool        `json:"keep_canonical"`
			}
			if err := decode(args, &in); err != nil {
				return nil, err
			}
			p, err := b.changeParams(nil, &in.changeInput)
			if err != nil {
				return nil, err
			}
			if in.MemberRevision < 1 {
				return nil, invalid("member_revision", errRevisionRequired)
			}
			return b.mutate(ctx, method, p.IdempotencyKey, ipc.TaskIdentityParams{
				ChangeTaskParams: p, MemberID: uuidArg(in.MemberID),
				MemberRevision: int64(in.MemberRevision), MemberPlan: in.MemberPlan, KeepCanonical: in.KeepCanonical,
			})
		},
	}
}

package sdkserve

import (
	"context"
	"errors"

	nodeproto "github.com/sparkwing-dev/sparkwing/sparkwing/protocol"
)

type codeKey struct{}

func withCode(ctx context.Context, binding *nodeproto.ProcessBinding) context.Context {
	return context.WithValue(ctx, codeKey{}, [2]string{binding.CodeName, binding.CodeNameUnknown})
}

// CodeName answers from the code the host sent at hello.
func CodeName(ctx context.Context) (string, error) {
	code, ok := ctx.Value(codeKey{}).([2]string)
	switch {
	case !ok:
		return "", errors.New("CodeName is only available inside a job or step body")
	case code[0] != "":
		return code[0], nil
	case code[1] != "":
		return "", errors.New(code[1])
	}
	return "", errors.New("this engine does not report a code name")
}

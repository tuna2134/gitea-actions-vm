package cloudinit

import (
	"os/exec"
	"strings"
)

// bashSyntaxCheck runs `bash -n` over the generated script.  It is skipped
// when bash is not installed on the test host.
func bashSyntaxCheck(script string) error {
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil
	}
	cmd := exec.Command(bash, "-n")
	cmd.Stdin = strings.NewReader(script)
	return cmd.Run()
}

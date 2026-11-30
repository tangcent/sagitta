//go:build windows

package platform

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
)

// windowsCredScript reads a generic credential from the Windows Credential
// Manager. The service name comes from SAGITTA_SERVICE in the environment,
// never from the command text, so a config value cannot inject PowerShell.
const windowsCredScript = `$ErrorActionPreference = 'Stop'
Add-Type -TypeDefinition @'
using System;
using System.Runtime.InteropServices;
public static class SagittaCred {
  [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
  public struct CREDENTIAL {
    public int Flags; public int Type; public IntPtr TargetName; public IntPtr Comment;
    public System.Runtime.InteropServices.ComTypes.FILETIME LastWritten;
    public int CredentialBlobSize; public IntPtr CredentialBlob; public int Persist;
    public int AttributeCount; public IntPtr Attributes; public IntPtr TargetAlias; public IntPtr UserName;
  }
  [DllImport("advapi32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
  public static extern bool CredRead(string target, int type, int reserved, out IntPtr cred);
  [DllImport("advapi32.dll")]
  public static extern void CredFree(IntPtr cred);
}
'@
$target = 'sagitta:' + $env:SAGITTA_SERVICE
$ptr = [IntPtr]::Zero
if (-not [SagittaCred]::CredRead($target, 1, 0, [ref]$ptr)) { exit 1 }
try {
  $c = [Runtime.InteropServices.Marshal]::PtrToStructure($ptr, [type][SagittaCred+CREDENTIAL])
  $bytes = New-Object byte[] $c.CredentialBlobSize
  [Runtime.InteropServices.Marshal]::Copy($c.CredentialBlob, $bytes, 0, $c.CredentialBlobSize)
  [Text.Encoding]::Unicode.GetString($bytes)
} finally { [SagittaCred]::CredFree($ptr) }
`

func resolveKeychain(ref, service string) (string, error) {
	cmd := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", windowsCredScript)
	// PowerShell and Add-Type need the usual profile and TEMP variables.
	cmd.Env = append(os.Environ(), "SAGITTA_SERVICE="+service)
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%w: credential reference %s: not found in the Windows Credential Manager (add it with `cmdkey /generic:sagitta:%s /user:sagitta /pass:...`)", ErrCredentials, ref, service)
	}
	return string(bytes.TrimSpace(out)), nil
}

# Portal 免安装运行脚本（Windows），由 Beacon 的 /run.ps1 提供，代入版本号与源站：
#   irm <beacon>/run.ps1 | iex
#   & ([scriptblock]::Create((irm <beacon>/run.ps1))) --no-desktop
# 下载 gzip 压缩的二进制，对照 Release 的 checksums.txt 校验后解压到
# %LOCALAPPDATA%\portal\<version>\portal.exe 并运行，参数透传；下载新版本后删除其他版本的缓存。
# 整个脚本包在函数里，下载被截断时不会执行半截命令；出错时不调用 exit，避免关闭用户的 PowerShell 窗口。

function Invoke-Portal {
	$ErrorActionPreference = 'Stop'
	$ProgressPreference = 'SilentlyContinue' # Windows PowerShell 5.1 显示进度条时下载很慢
	$version = '__PORTAL_VERSION__'
	$origin = '__PORTAL_ORIGIN__'

	if (-not $version) {
		Write-Error 'portal: this Beacon has no Host release configured (HOST_VERSION)'
		return
	}
	if ($PSVersionTable.PSEdition -eq 'Core' -and -not $IsWindows) {
		Write-Error "portal: run.ps1 is for Windows; on macOS / Linux use: curl -fsSL $origin/run | sh"
		return
	}

	$arch = $null
	try {
		$arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()
	} catch {
		$arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
	}
	switch ($arch) {
		{ $_ -in 'X64', 'AMD64' } { $arch = 'amd64' }
		{ $_ -eq 'Arm64' } { $arch = 'arm64' }
		default {
			Write-Error "portal: unsupported architecture: $arch"
			return
		}
	}

	$name = "portal-windows-$arch.exe.gz"
	$root = Join-Path $env:LOCALAPPDATA 'portal'
	$dir = Join-Path $root $version
	$bin = Join-Path $dir 'portal.exe'

	if (-not (Test-Path -LiteralPath $bin -PathType Leaf)) {
		# Windows PowerShell 5.1 默认可能不启用 TLS 1.2。
		[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
		New-Item -ItemType Directory -Force -Path $dir | Out-Null
		$gz = Join-Path $dir ".portal-$PID.gz.tmp"
		$tmp = Join-Path $dir ".portal-$PID.tmp"
		$sums = Join-Path $dir ".checksums-$PID.tmp"
		try {
			Write-Host "portal: downloading $version (windows/$arch)..."
			Invoke-WebRequest -UseBasicParsing -Uri "$origin/dl/$version/checksums.txt" -OutFile $sums
			$want = $null
			foreach ($line in Get-Content -LiteralPath $sums) {
				$hash, $file = $line -split '\s+', 2
				if ($file -eq $name -or $file -eq "*$name") { $want = $hash.ToLowerInvariant() }
			}
			if (-not $want) {
				Write-Error "portal: $name not found in checksums.txt"
				return
			}
			Invoke-WebRequest -UseBasicParsing -Uri "$origin/dl/$version/windows/$arch" -OutFile $gz
			$got = (Get-FileHash -LiteralPath $gz -Algorithm SHA256).Hash.ToLowerInvariant()
			if ($got -ne $want) {
				Write-Error "portal: checksum mismatch for $name (expected $want, got $got)"
				return
			}
			# Windows PowerShell 5.1 也自带 GZipStream，不依赖外部命令。
			$in = [IO.File]::OpenRead($gz)
			try {
				$out = [IO.File]::Create($tmp)
				try {
					$unzip = New-Object IO.Compression.GZipStream($in, [IO.Compression.CompressionMode]::Decompress)
					$unzip.CopyTo($out)
				} finally {
					$out.Dispose()
				}
			} finally {
				$in.Dispose()
			}
			Move-Item -LiteralPath $tmp -Destination $bin -Force
		} finally {
			Remove-Item -LiteralPath $gz, $tmp, $sums -Force -ErrorAction SilentlyContinue
		}
		# 删除其他版本的缓存。只删名字像版本号的目录；仍在运行的旧版本文件被占用，删不掉就跳过。
		Get-ChildItem -LiteralPath $root -Directory -ErrorAction SilentlyContinue |
			Where-Object { $_.Name -ne $version -and $_.Name -match '^\d+\.\d+\.\d+' } |
			ForEach-Object { Remove-Item -LiteralPath $_.FullName -Recurse -Force -ErrorAction SilentlyContinue }
	}

	# 没有自行指定时，连接提供这个脚本的 Beacon（自部署时无需再加 --beacon）；结束后恢复，不影响当前会话。
	$hadBeacon = Test-Path Env:PORTAL_BEACON
	if (-not $hadBeacon) { $env:PORTAL_BEACON = $origin }
	try {
		& $bin @args
	} finally {
		if (-not $hadBeacon) { Remove-Item Env:PORTAL_BEACON -ErrorAction SilentlyContinue }
	}
}

Invoke-Portal @args

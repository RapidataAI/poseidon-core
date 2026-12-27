package runspec

import "strings"

// allowedRunEnvExact lists explicit credential/project keys exempted from broader toolchain prefixes.
var allowedRunEnvExact = map[string]bool{
	"NPM_CONFIG_TOKEN":           true,
	"UV_PUBLISH_TOKEN":           true,
	"CARGO_REGISTRY_TOKEN":       true,
	"NUGET_AUTH_TOKEN":           true,
	"GEM_HOST_API_KEY":           true,
	"TWINE_USERNAME":             true,
	"TWINE_PASSWORD":             true,
	"HEX_API_KEY":                true,
	"PDM_PUBLISH_USERNAME":       true,
	"PDM_PUBLISH_PASSWORD":       true,
	"HATCH_INDEX_USER":           true,
	"HATCH_INDEX_AUTH":           true,
	"ANSIBLE_VAULT_PASSWORD":     true,
	"NODE_ENV":                   true,
	"NODE_AUTH_TOKEN":            true,
	"RSYNC_PASSWORD":             true,
	"CLOUDSDK_AUTH_ACCESS_TOKEN": true,
	"CLOUDSDK_CORE_PROJECT":      true,
}

// forbiddenRunEnvExact lists shell, linker, compiler, CA, proxy, and toolchain execution hooks
// that redirect traffic or run code outside an approved write-run script.
var forbiddenRunEnvExact = map[string]bool{
	"PATH": true, "HOME": true, "SHELL": true, "LC_ALL": true, "IFS": true,
	"BASH_ENV": true, "ENV": true, "FPATH": true, "SHELLOPTS": true, "BASHOPTS": true, "PS4": true,
	"PROMPT_COMMAND": true, "CDPATH": true, "GLOBIGNORE": true, "TMPDIR": true,
	"ZDOTDIR": true, "GCONV_PATH": true, "LOCPATH": true, "NLSPATH": true, "GLIBC_TUNABLES": true,
	"HOSTALIASES": true, "RESOLV_HOST_CONF": true, "LOCALDOMAIN": true, "RES_OPTIONS": true,
	"OPENSSL": true, "SSLKEYLOGFILE": true,
	"CURL_HOME": true, "WGETRC": true, "NETRC": true,
	"DOCKER_HOST": true, "DOCKER_CONFIG": true, "DOCKER_CERT_PATH": true,
	"DOCKER_TLS_VERIFY": true, "DOCKER_CONTEXT": true,
	"NODE": true, "NPM_EXECPATH": true,
	"VIRTUAL_ENV":  true,
	"HARNESS_PERL": true, "HARNESS_PERL_SWITCHES": true, "HARNESS_OPTIONS": true, "PROVE_SWITCHES": true,
	"PHPRC": true, "PHP_INI_SCAN_DIR": true,
	"ERL_AFLAGS": true, "ERL_FLAGS": true, "ERL_ZFLAGS": true,
	"R_PROFILE": true, "R_PROFILE_USER": true, "R_ENVIRON": true, "R_ENVIRON_USER": true,
	"R_LIBS": true, "R_LIBS_USER": true, "R_LIBS_SITE": true,
	"JAVAC_OPTS": true, "CLASSPATH": true, "MAVEN_OPTS": true, "MAVEN_ARGS": true,
	"SBT_OPTS": true, "ANT_OPTS": true, "ANT_ARGS": true,
	"SSL_CERT_FILE": true, "SSL_CERT_DIR": true,
	"CURL_CA_BUNDLE": true, "REQUESTS_CA_BUNDLE": true,
	"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH": true, "GRPC_PROXY": true,
	"TF_CLI_CONFIG_FILE": true, "TERRAFORM_CONFIG": true, "TF_REATTACH_PROVIDERS": true,
	"TF_PLUGIN_CACHE_DIR": true, "TF_DATA_DIR": true,
	"KUBERC": true, "KUBECONFIG": true,
	"GH_CONFIG_DIR": true, "GH_PAGER": true, "GH_EDITOR": true, "GH_BROWSER": true, "GH_TOKEN": true, "GH_HOST": true,
	"VAULT_CACERT": true, "VAULT_CAPATH": true, "VAULT_SKIP_VERIFY": true, "VAULT_PROXY_ADDR": true,
	"PSQLRC": true, "PSQL_PAGER": true, "PSQL_EDITOR": true,
	"PGPASSFILE": true, "PGSERVICEFILE": true, "PGSYSCONFDIR": true, "PGSSLROOTCERT": true, "PGSSLMODE": true,
	"PGHOST": true, "PGPORT": true, "PGDATABASE": true, "PGUSER": true, "PGOPTIONS": true,
	"MYSQL_HOME": true, "LIBMYSQL_PLUGIN_DIR": true, "LIBMYSQL_PLUGINS": true, "PUB_HOSTED_URL": true,
	"AWS_CONFIG_FILE": true, "AWS_SHARED_CREDENTIALS_FILE": true, "AWS_CA_BUNDLE": true, "AWS_PAGER": true,
	"AWS_PROFILE": true, "AWS_WEB_IDENTITY_TOKEN_FILE": true,
	"GOOGLE_EXTERNAL_ACCOUNT_ALLOW_EXECUTABLES": true, "GOOGLE_APPLICATION_CREDENTIALS": true,
	"STORAGE_EMULATOR_HOST": true, "PUBSUB_EMULATOR_HOST": true, "FIRESTORE_EMULATOR_HOST": true,
	"BIGTABLE_EMULATOR_HOST": true, "SPANNER_EMULATOR_HOST": true,
	"BOTO_CONFIG": true, "BOTO_PATH": true,
	"HTTP_PROXY": true, "HTTPS_PROXY": true, "ALL_PROXY": true, "NO_PROXY": true, "FTP_PROXY": true,
	"CC": true, "CXX": true, "AR": true, "LD": true, "AS": true, "NM": true, "RANLIB": true,
	"CPP": true, "FC": true, "OBJCOPY": true, "STRIP": true, "GCCGO": true, "SWIG": true, "SWIG_FEATURES": true,
	"CC_FOR_TARGET": true, "CXX_FOR_TARGET": true,
	"GCC_EXEC_PREFIX": true, "COMPILER_PATH": true, "LIBRARY_PATH": true,
	"CPATH": true, "C_INCLUDE_PATH": true, "CPLUS_INCLUDE_PATH": true, "OBJC_INCLUDE_PATH": true,
	"COLLECT_GCC": true, "COLLECT_GCC_OPTIONS": true,
	"CFLAGS": true, "CXXFLAGS": true, "CPPFLAGS": true, "LDFLAGS": true,
	"ASFLAGS": true, "FFLAGS": true, "FCFLAGS": true, "ARFLAGS": true,
	"MAKE": true, "MAKEFLAGS": true, "MAKEFILES": true, "CMAKE": true,
	"PKG_CONFIG": true,
	"GO":         true, "GOFLAGS": true, "GOENV": true, "GOAUTH": true, "GOWORK": true, "GODEBUG": true,
	"GOPROXY": true, "GONOSUMDB": true, "GONOSUMCHECK": true,
	"GOSUMDB": true, "GOPRIVATE": true, "GONOPROXY": true, "GOINSECURE": true,
	"GOROOT": true, "GOTOOLCHAIN": true, "GOPATH": true, "GOCACHE": true, "GOCACHEPROG": true,
	"GOBIN": true, "GOMODCACHE": true,
	"RUSTC": true, "RUSTDOC": true, "RUSTDOCFLAGS": true,
	"RUSTC_WRAPPER": true, "RUSTC_WORKSPACE_WRAPPER": true, "RUSTFLAGS": true,
	"GIT_SSH": true, "GIT_SSH_COMMAND": true, "GIT_ASKPASS": true,
	"GIT_CONFIG": true, "GIT_CONFIG_GLOBAL": true, "GIT_CONFIG_SYSTEM": true,
	"GIT_CONFIG_PARAMETERS": true, "GIT_CONFIG_COUNT": true, "GIT_EXEC_PATH": true,
	"GIT_TEMPLATE_DIR": true, "GIT_EXTERNAL_DIFF": true, "GIT_PAGER": true,
	"GIT_EDITOR": true, "GIT_SEQUENCE_EDITOR": true, "GIT_PROXY_COMMAND": true,
	"GIT_DIR": true, "GIT_COMMON_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true,
	"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true,
	"GIT_SSL_CAINFO": true, "GIT_SSL_CAPATH": true, "GIT_SSL_NO_VERIFY": true,
	"GIT_HTTP_PROXY_AUTHMETHOD": true, "GIT_CORE_SSHCOMMAND": true,
	"GIT_CURL_VERBOSE": true, "GIT_ALLOW_PROTOCOL": true,
	"SSH_ASKPASS": true, "SSH_ASKPASS_REQUIRE": true, "SSH_AUTH_SOCK": true, "SSH_AGENT_PID": true,
	"RSH": true, "SVN_SSH": true, "CVS_RSH": true, "CVS_SERVER": true, "CVSEDITOR": true, "SVN_EDITOR": true,
	"PAGER": true, "MANPAGER": true, "MANOPT": true, "MORE": true,
	"LESS": true, "LESSOPEN": true, "LESSCLOSE": true, "LESSFILTER": true,
	"BROWSER": true, "EDITOR": true, "VISUAL": true, "KUBE_EDITOR": true, "SUDO_EDITOR": true, "SUDO_ASKPASS": true,
	"EXINIT": true, "VIMINIT": true, "GVIMINIT": true, "AWKPATH": true, "AWKLIBPATH": true, "M4PATH": true,
	"TAR_OPTIONS": true, "GZIP": true, "BZIP": true, "BZIP2": true, "XZ_OPT": true, "XZ_DEFAULTS": true,
	"ZIPOPT": true, "UNZIP": true, "UNZIPOPT": true, "GREP_OPTIONS": true, "DIFF_OPTIONS": true,
	"DATA_DIR": true, "POSEIDON_RUN_ID": true, "POSEIDON_RUN_SHA256": true, "POSEIDON_RUN_CAPABILITIES": true,
}

// Denylist prefixes for runtime/toolchain control; add any new toolchain's prefix here.
var forbiddenRunEnvPrefixes = []string{
	"LD_", "DYLD_", "BASH_FUNC_", "XDG_", "TF_CLI_ARGS", "LUA_", "AWS_ENDPOINT_URL",
	"PYTHON", "_PYTHON_", "PERL", "CPAN_", "RUBY", "NODE_", "JAVA_", "_JAVA_", "JDK_",
	"OPENSSL_", "GNUPG", "APT_", "DPKG_", "KUBECTL_", "KUSTOMIZE_", "RIPGREP_", "RSYNC_",
	"GIT_CONFIG_KEY_", "GIT_CONFIG_VALUE_", "GIT_TRACE",
	"NPM_CONFIG_", "YARN_", "PNPM_", "COREPACK_", "DENO_", "BUN_", "COMPOSER_",
	"PIP_", "PIPENV_", "PDM_", "HATCH_", "PIPX_", "UV_", "TWINE_", "POETRY_", "CONDA_",
	"CARGO_", "RUSTUP_", "HELM_", "GRADLE_", "CLOUDSDK_", "DOTNET_", "CORECLR_", "COMPLUS_", "NUGET_", "BUNDLE_", "GEM_",
	"HEX_", "MIX_", "JULIA_", "ANSIBLE_", "CMAKE_", "CCACHE_", "HG", "SYSTEMD_",
	"CGO_", "PKG_CONFIG_",
}

func isAllowedRunEnvKey(upper string) bool {
	if allowedRunEnvExact[upper] {
		return true
	}
	if strings.HasPrefix(upper, "CARGO_REGISTRIES_") && strings.HasSuffix(upper, "_TOKEN") {
		return true
	}
	if strings.HasPrefix(upper, "NPM_CONFIG_") && strings.HasSuffix(upper, "_AUTHTOKEN") {
		return true
	}
	return false
}

// IsForbiddenRunEnvKey reports whether name is a runtime-control or runner-owned env variable
// forbidden in provider output, passthrough credentials, and runner script environments.
func IsForbiddenRunEnvKey(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if isAllowedRunEnvKey(upper) {
		return false
	}
	if forbiddenRunEnvExact[upper] {
		return true
	}
	for _, p := range forbiddenRunEnvPrefixes {
		if strings.HasPrefix(upper, p) {
			return true
		}
	}
	return false
}

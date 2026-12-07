package hostmgmt

// The marker tables of Keleustes' scanner (crates/kls-scan/src/context), so a
// machine belai reports for reads the same as one Keleustes scans. Change
// them there first.

// contextSkipDirs are never descended into.
var contextSkipDirs = []string{
	".git",
	"node_modules",
	"vendor",
	"target",
	"dist",
	"build",
	".vulnesis",
	".vulnetix",
	".idea",
	".vscode",
	".venv",
	"venv",
	"__pycache__",
	".tox",
	".terraform",
	".next",
	".nuxt",
	".cache",
	".gradle",
	"bower_components",
	".direnv",
	".mypy_cache",
	".pytest_cache",
	".ruff_cache",
}

// contextLanguages is extension to language.
var contextLanguages = [][2]string{
	{"rs", "rust"},
	{"go", "go"},
	{"py", "python"},
	{"pyi", "python"},
	{"js", "javascript"},
	{"mjs", "javascript"},
	{"cjs", "javascript"},
	{"jsx", "javascript"},
	{"ts", "typescript"},
	{"mts", "typescript"},
	{"cts", "typescript"},
	{"tsx", "typescript"},
	{"vue", "vue"},
	{"svelte", "svelte"},
	{"java", "java"},
	{"kt", "kotlin"},
	{"kts", "kotlin"},
	{"scala", "scala"},
	{"groovy", "groovy"},
	{"clj", "clojure"},
	{"cljs", "clojure"},
	{"rb", "ruby"},
	{"php", "php"},
	{"cs", "csharp"},
	{"fs", "fsharp"},
	{"vb", "visualbasic"},
	{"swift", "swift"},
	{"m", "objective-c"},
	{"mm", "objective-c"},
	{"c", "c"},
	{"h", "c"},
	{"cc", "cpp"},
	{"cpp", "cpp"},
	{"cxx", "cpp"},
	{"hpp", "cpp"},
	{"hh", "cpp"},
	{"dart", "dart"},
	{"ex", "elixir"},
	{"exs", "elixir"},
	{"erl", "erlang"},
	{"hs", "haskell"},
	{"ml", "ocaml"},
	{"zig", "zig"},
	{"nim", "nim"},
	{"jl", "julia"},
	{"r", "r"},
	{"lua", "lua"},
	{"pl", "perl"},
	{"pm", "perl"},
	{"sh", "shell"},
	{"bash", "shell"},
	{"zsh", "shell"},
	{"fish", "shell"},
	{"ps1", "powershell"},
	{"tf", "hcl"},
	{"hcl", "hcl"},
	{"nix", "nix"},
	{"sol", "solidity"},
	{"proto", "protobuf"},
	{"sql", "sql"},
	{"cr", "crystal"},
	{"v", "v"},
}

// contextScanners is path to scanner; a trailing slash names a directory.
var contextScanners = [][2]string{
	{".semgrep.yml", "semgrep"},
	{".semgrep.yaml", "semgrep"},
	{".semgrep/", "semgrep"},
	{".semgrepignore", "semgrep"},
	{".gitleaks.toml", "gitleaks"},
	{".gitleaksignore", "gitleaks"},
	{"trivy.yaml", "trivy"},
	{".trivy.yaml", "trivy"},
	{".trivyignore", "trivy"},
	{".github/codeql/", "codeql"},
	{".github/dependabot.yml", "dependabot"},
	{".github/dependabot.yaml", "dependabot"},
	{"renovate.json", "renovate"},
	{"renovate.json5", "renovate"},
	{".renovaterc", "renovate"},
	{".renovaterc.json", "renovate"},
	{".github/renovate.json", "renovate"},
	{".github/renovate.json5", "renovate"},
	{".snyk", "snyk"},
	{".checkov.yml", "checkov"},
	{".checkov.yaml", "checkov"},
	{".hadolint.yaml", "hadolint"},
	{".hadolint.yml", "hadolint"},
	{".grype.yaml", "grype"},
	{".grype.yml", "grype"},
	{"osv-scanner.toml", "osv-scanner"},
	{"deny.toml", "cargo-deny"},
	{".cargo/audit.toml", "cargo-audit"},
	{".bandit", "bandit"},
	{".tflint.hcl", "tflint"},
	{".kics.yml", "kics"},
	{".tfsec/", "tfsec"},
	{".trufflehogignore", "trufflehog"},
	{".vulnesis/", "vulnesis"},
	{".vulnetix/", "vulnesis"},
}

// contextIaC is file name to infrastructure kind.
var contextIaC = [][2]string{
	{"cdk.json", "cdk"},
	{"Pulumi.yaml", "pulumi"},
	{"Pulumi.yml", "pulumi"},
	{"serverless.yml", "serverless"},
	{"serverless.yaml", "serverless"},
	{"serverless.ts", "serverless"},
	{"kustomization.yaml", "kustomize"},
	{"kustomization.yml", "kustomize"},
	{"ansible.cfg", "ansible"},
	{"galaxy.yml", "ansible"},
	{"wrangler.toml", "wrangler"},
	{"wrangler.json", "wrangler"},
	{"wrangler.jsonc", "wrangler"},
	{"samconfig.toml", "cloudformation"},
}

// contextCloudFiles is file name to cloud.
var contextCloudFiles = [][2]string{
	{"app.yaml", "gcp"},
	{"cloudbuild.yaml", "gcp"},
	{"cloudbuild.yml", "gcp"},
	{"firebase.json", "gcp"},
	{"amplify.yml", "aws"},
	{"buildspec.yml", "aws"},
	{"buildspec.yaml", "aws"},
	{"fly.toml", "fly"},
	{"vercel.json", "vercel"},
	{"netlify.toml", "netlify"},
	{"render.yaml", "render"},
	{"heroku.yml", "heroku"},
	{"Procfile", "heroku"},
}

// contextIaCClouds is infrastructure kind to cloud.
var contextIaCClouds = [][2]string{
	{"cdk", "aws"},
	{"cloudformation", "aws"},
	{"serverless", "aws"},
	{"wrangler", "cloudflare"},
	{"bicep", "azure"},
	{"kubernetes", "kubernetes"},
	{"helm", "kubernetes"},
	{"kustomize", "kubernetes"},
}

// contextTFProviders is Terraform provider to cloud.
var contextTFProviders = [][2]string{
	{"aws", "aws"},
	{"awscc", "aws"},
	{"google", "gcp"},
	{"google-beta", "gcp"},
	{"azurerm", "azure"},
	{"azuread", "azure"},
	{"azapi", "azure"},
	{"cloudflare", "cloudflare"},
	{"digitalocean", "digitalocean"},
	{"kubernetes", "kubernetes"},
	{"helm", "kubernetes"},
	{"oci", "oracle"},
	{"linode", "linode"},
	{"hcloud", "hetzner"},
	{"vercel", "vercel"},
	{"fastly", "fastly"},
	{"heroku", "heroku"},
	{"vultr", "vultr"},
	{"scaleway", "scaleway"},
	{"alicloud", "alibaba"},
}

// contextRepoRegistries is registry config in a repository to ecosystem.
var contextRepoRegistries = [][2]string{
	{".npmrc", "npm"},
	{".yarnrc.yml", "npm"},
	{"pip.conf", "pypi"},
	{"uv.toml", "pypi"},
	{".cargo/config.toml", "cargo"},
	{".cargo/config", "cargo"},
	{"nuget.config", "nuget"},
	{"NuGet.Config", "nuget"},
	{".bundle/config", "gem"},
	{".mvn/settings.xml", "maven"},
}

// packageFirewallMarkers mean a registry config goes through the Package Firewall.
var packageFirewallMarkers = []string{
	"packages.vulnetix.com",
	"packages.vulnes.is",
	"Vulnetix Package Firewall",
	"Vulnesis Package Firewall",
}

// contextUserRegistries is registry config in the home folder to ecosystem.
var contextUserRegistries = [][2]string{
	{".npmrc", "npm"},
	{".yarnrc.yml", "npm"},
	{".config/pip/pip.conf", "pypi"},
	{".pip/pip.conf", "pypi"},
	{".config/uv/uv.toml", "pypi"},
	{".cargo/config.toml", "cargo"},
	{".gemrc", "gem"},
	{".bundle/config", "gem"},
	{".m2/settings.xml", "maven"},
	{".nuget/NuGet/NuGet.Config", "nuget"},
	{".config/composer/config.json", "composer"},
	{".composer/config.json", "composer"},
	{".pub-cache/credentials.json", "pub"},
	{".hex/hex.config", "hex"},
	{".conan2/remotes.json", "conan"},
	{".Rprofile", "cran"},
	{".docker/daemon.json", "oci"},
	{".config/helm/repositories.yaml", "helm"},
}

// contextAIClients is AI client config in the home folder to client.
var contextAIClients = [][2]string{
	{".claude/settings.json", "claude"},
	{".claude/settings.local.json", "claude"},
	{".codex/config.toml", "codex"},
	{".continue/config.yaml", "continue"},
	{".continue/config.json", "continue"},
	{".aider.conf.yml", "aider"},
	{".bashrc", "shell"},
	{".zshrc", "shell"},
	{".config/fish/config.fish", "shell"},
	{".profile", "shell"},
}

// aiFirewallMarkers mean an AI client config goes through the AI Firewall.
var aiFirewallMarkers = []string{
	"guardrails.vulnetix.com",
	"guardrails.vulnes.is",
	"Vulnetix AI Firewall",
	"Vulnesis AI Firewall",
}

// contextCloudConfig is cloud CLI config in the home folder to cloud.
var contextCloudConfig = [][2]string{
	{".aws/config", "aws"},
	{".aws/credentials", "aws"},
	{".config/gcloud/configurations", "gcp"},
	{".azure/azureProfile.json", "azure"},
	{".kube/config", "kubernetes"},
	{".config/.wrangler", "cloudflare"},
	{".wrangler", "cloudflare"},
	{".config/doctl/config.yaml", "digitalocean"},
	{".fly/config.yml", "fly"},
	{".config/hcloud/cli.toml", "hetzner"},
	{".oci/config", "oracle"},
	{".pulumi/credentials.json", "pulumi"},
	{".terraform.d/credentials.tfrc.json", "terraform-cloud"},
}

// gitHookEvents are the client-side hook events git runs.
var gitHookEvents = []string{
	"applypatch-msg",
	"pre-applypatch",
	"post-applypatch",
	"pre-commit",
	"pre-merge-commit",
	"prepare-commit-msg",
	"commit-msg",
	"post-commit",
	"pre-rebase",
	"post-checkout",
	"post-merge",
	"pre-push",
	"post-rewrite",
	"pre-auto-gc",
	"reference-transaction",
	"push-to-checkout",
}

// lefthookFiles are lefthook's shared config names.
var lefthookFiles = []string{
	"lefthook.yml",
	"lefthook.yaml",
	".lefthook.yml",
	".lefthook.yaml",
	"lefthook.json",
	".lefthook.json",
}

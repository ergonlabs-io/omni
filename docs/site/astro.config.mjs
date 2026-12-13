// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import starlightLlmsTxt from 'starlight-llms-txt';

// https://astro.build/config
export default defineConfig({
	// `starlight-llms-txt` needs an absolute `site` to build the URLs it lists
	// in llms.txt/llms-full.txt (Astro also uses it for the sitemap).
	// The docs are served from the ergonlabs marketing site, one path segment
	// per product, so `base` has to match where the built `dist/` is copied to.
	site: 'https://ergonlabs.io',
	base: '/docs/omni',
	integrations: [
		starlight({
			title: 'omni',
			description: 'An AI assistant that works on your own files, and asks you before anything risky.',
			// Overrides Starlight's theme tokens only (accent, greys, fonts) so
			// these docs match ergonlabs.io, which serves them.
			customCss: ['./src/styles/custom.css'],
			// No `social` entry: the repo has no public GitHub home yet. Add one
			// here once it does.
			plugins: [
				// Generates /llms.txt and /llms-full.txt at build time -- the
				// reason this project uses Starlight instead of a Go-native doc
				// generator. See docs/site/README.md.
				starlightLlmsTxt(),
			],
			// The sidebar spine follows the shape of the product, not the shape
			// of the implementation plan. A sidebar entry that points at a page
			// that doesn't exist fails the build, so a group (or an item within
			// it) stays commented out until its page lands. Uncomment an item
			// (and add its page under src/content/docs/<slug>/) as content
			// arrives; keep the group order and item labels as written.
			sidebar: [
				// Way back to the site that serves these docs. External links are
				// left untouched by `base`, so this one is written in full.
				{ label: '← ergonlabs.io', link: 'https://ergonlabs.io/' },
				{
					label: 'Getting started',
					items: [
						{ label: 'Introduction', slug: 'getting-started/introduction' },
						{ label: 'Installation', slug: 'getting-started/installation' },
						{ label: 'Your first task', slug: 'getting-started/first-task' },
						{ label: 'Command-line quickstart', slug: 'getting-started/quickstart' },
						{ label: 'Upgrade and uninstall', slug: 'getting-started/upgrade-uninstall' },
					],
				},
				{
					label: 'Configuration',
					items: [
						{ label: 'Configuration file', slug: 'configuration/configuration-file' },
						{ label: 'API keys and credentials', slug: 'configuration/credentials' },
						{ label: 'Inference gateways', slug: 'configuration/gateways' },
						{ label: 'Per-project config', slug: 'configuration/per-project-config' },
						{ label: 'Project settings', slug: 'configuration/project-settings' },
						{ label: 'Permissions', slug: 'configuration/permissions' },
						{ label: 'Organization policy', slug: 'configuration/organization-policy' },
						{ label: 'Environment variables', slug: 'configuration/environment-variables' },
					],
				},
				{
					label: 'Interception',
					items: [
						{ label: 'How interception works', slug: 'interception/how-it-works' },
						{ label: 'Model routing', slug: 'interception/model-routing' },
						{ label: 'All-traffic mode and the CA', slug: 'interception/all-traffic' },
					],
				},
				{
					label: 'Agents',
					items: [
						{ label: 'Claude Code', slug: 'agents/claude-code' },
						{ label: 'Codex', slug: 'agents/codex' },
						{ label: 'Custom profiles', slug: 'agents/custom-profiles' },
						{ label: 'What protects them', slug: 'agents/wrapped-protection' },
					],
				},
				{
					label: 'Sessions',
					items: [
						{ label: 'Native sessions', slug: 'sessions/native-sessions' },
						{ label: 'Desktop app', slug: 'sessions/desktop-app' },
						{ label: 'Undo and the Trash', slug: 'sessions/undo' },
						{ label: 'Schedules', slug: 'sessions/schedules' },
						{ label: 'Working together', slug: 'sessions/messaging' },
						{ label: 'The browser', slug: 'sessions/browser' },
						{ label: 'Documents', slug: 'sessions/documents' },
						{ label: 'Recorded sessions', slug: 'sessions/recorded-sessions' },
						{ label: 'Editors with ACP', slug: 'sessions/editors-acp' },
						{ label: 'Redaction', slug: 'sessions/redaction' },
						{ label: 'MCP servers', slug: 'sessions/mcp-servers' },
						{ label: 'Skills', slug: 'sessions/skills' },
					],
				},
				{
					label: 'Reference',
					items: [
						{ label: 'CLI', slug: 'reference/cli' },
						{ label: 'Receipts and limits', slug: 'reference/receipts' },
						{ label: 'Model cost reports', slug: 'reference/report' },
						{ label: 'Config schema', slug: 'reference/config-schema' },
						{ label: 'Client protocol', slug: 'reference/protocol' },
						{ label: 'On-disk formats', slug: 'reference/on-disk-formats' },
						{ label: 'omni doc', slug: 'reference/omni-doc' },
						{ label: 'Troubleshooting', slug: 'reference/troubleshooting' },
					],
				},
				{
					label: 'Experimental',
					collapsed: true,
					items: [
						{ label: 'Self-hosted relay', slug: 'configuration/self-hosted-relay' },
						{ label: 'Relay on Kubernetes', slug: 'configuration/relay-kubernetes' },
						{ label: 'Replay as eval', slug: 'reference/eval' },
						{ label: 'Segment routing', slug: 'reference/routing' },
					],
				},
			],
		}),
	],
});

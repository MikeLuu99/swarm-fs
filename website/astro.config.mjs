// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import { satteri } from '@astrojs/markdown-satteri';
import { mermaid } from './src/plugins/mermaid.mjs';

export default defineConfig({
	site: 'https://mikeluu99.github.io',
	base: '/swarm-fs',
	markdown: { processor: satteri({ mdastPlugins: [mermaid] }) },
	integrations: [
		starlight({
			title: 'swarm-fs',
			customCss: ['./src/styles/diagrams.css'],
			description: 'An RBAC filesystem for teams and AI agents, built on JuiceFS.',
			editLink: {
				baseUrl: 'https://github.com/MikeLuu99/swarm-fs/edit/main/website/',
			},
			components: {
				ThemeProvider: './src/components/ThemeProvider.astro',
			},
			social: [
				{ icon: 'github', label: 'GitHub', href: 'https://github.com/MikeLuu99/swarm-fs' },
			],
			sidebar: [
				{ label: 'Home', link: '/' },
				{
					label: 'Get started',
					items: [
						{ slug: 'getting-started/introduction', label: 'Introduction' },
						{ slug: 'getting-started/build-and-test', label: 'Build and test' },
						{ slug: 'getting-started/how-it-works', label: 'How access control works' },
					],
				},
				{
					label: 'Administrators',
					items: [
						{ slug: 'admin/storage', label: 'Storage with PostgreSQL and R2' },
						{ slug: 'admin/gateway', label: 'Configure the gateway' },
						{ slug: 'admin/local-docker', label: 'Host locally with Docker' },
						{ slug: 'admin/dashboard', label: 'Manage access in the dashboard' },
						{ slug: 'admin/fly', label: 'Deploy to Fly.io' },
					],
				},
				{
					label: 'Developers',
					items: [
						{ slug: 'developers/mount', label: 'Mount a project' },
						{ slug: 'developers/linux', label: 'Linux client' },
						{ slug: 'developers/macos', label: 'macOS client' },
						{ slug: 'developers/troubleshooting', label: 'Revocation and troubleshooting' },
					],
				},
				{
					label: 'Agents',
					items: [
						{ slug: 'agents/run', label: 'Run an agent' },
						{ slug: 'agents/client', label: 'Mount-free clients and execution' },
						{ slug: 'agents/mcp', label: 'Connect an MCP harness' },
						{ slug: 'agents/runtimes', label: 'CPU runtimes and training' },
						{ slug: 'agents/stateful', label: 'Persistent agent state' },
						{ slug: 'agents/traces', label: 'Telemetry and Trace' },
						{ slug: 'agents/board', label: 'Optional message board' },
						{ slug: 'agents/validation', label: 'Collaboration validation' },
						{ slug: 'agents/sandbox', label: 'Sandbox boundary' },
					],
				},
				{
					label: 'Reference',
					items: [{ autogenerate: { directory: 'reference' } }],
				},
			],
		}),
	],
});

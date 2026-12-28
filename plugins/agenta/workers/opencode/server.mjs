import { callArgs, run } from '../../process.mjs';

// OpenCode read workers cannot run the shell. Expose the same local CLI
// methods through a worker-scoped native tool with no arbitrary arguments.
export async function setupWorkerBridge(context, { managed = !!process.env.AGENTA_TOKEN, invoke = run } = {}) {
    if (!managed) return;
    await context.tool.transform((editor) => editor.add({
        name: 'agenta',
        description: 'Run an Agenta CLI method for this worker. Start with receive. Use help for method options.',
        options: { codemode: false },
        input: {
            type: 'object',
            properties: {
                method: { type: 'string' },
                params: { type: 'object', additionalProperties: true },
            },
            required: ['method'],
            additionalProperties: false,
        },
        async execute({ method, params = {} }, { signal }) {
            const result = await invoke(callArgs(method), params, signal);
            return { content: JSON.stringify(result) };
        },
    }));
}

export default {
    id: 'agenta-worker-cli',
    setup: setupWorkerBridge,
};

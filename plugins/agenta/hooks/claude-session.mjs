import { appendFileSync, readFileSync } from 'node:fs';
if (!process.env.AGENTA_TOKEN && process.env.CLAUDE_ENV_FILE) {
    const { session_id: id } = JSON.parse(readFileSync(0, 'utf8'));
    if (typeof id === 'string' && /^[0-9a-f-]{36}$/i.test(id)) {
        appendFileSync(process.env.CLAUDE_ENV_FILE,
            '\nexport AGENTA_MAIN_AGENT=claude\nexport AGENTA_MAIN_SESSION=' + id + '\n');
    }
}

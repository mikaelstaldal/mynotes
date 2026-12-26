export function Requester({ value }: { value: string }) {
    const separator = value.indexOf(' | ');
    const address = separator < 0 ? value : value.slice(0, separator);
    const agent = separator < 0 ? '' : value.slice(separator + 3);
    return <><dt>Observed client IP</dt><dd>{address}</dd>
        <dt>User-Agent (client supplied)</dt><dd>{agent}</dd>
        <dt>Identity</dt><dd>Neither address nor User-Agent proves identity. A loopback address does not establish a local login.</dd></>;
}

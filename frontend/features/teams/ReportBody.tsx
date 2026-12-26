import { PlainText } from "./shared";

// Interpret only platform-generated report envelopes. Never render provider
// HTML, links or embedded images. Keep the exact original for inspection.
export function ReportBody({text}: {text:string}) {
  let result: unknown;
  try { result = JSON.parse(text); } catch { /* ordinary prose */ }
  if (Array.isArray(result) && result.length && result.every(item =>
    item && typeof item.step_id === "string" && item.report && typeof item.report === "object" &&
    !Array.isArray(item.report) && Object.keys(item.report).length &&
    Object.keys(item).length === 2)) {
    return <>
      {result.map(({step_id,report}, index) => <section key={index}>
        <h3>{step_id}</h3>
        <dl>{Object.entries(report).map(([key,value]) => <div key={key}>
          <dt><strong>{key.replaceAll("_"," ")}</strong></dt>
          <dd className="team-text">{typeof value === "string" ? value : JSON.stringify(value)}</dd>
        </div>)}</dl>
      </section>)}
      <details><summary>Original report</summary><PlainText>{text}</PlainText></details>
    </>;
  }
  if (result === undefined && text.includes("**")) {
    return <div className="team-text">{text.split(/(\*\*[^*\n]+\*\*)/g).map((part,i) =>
      i % 2 ? <strong key={i}>{part.slice(2,-2)}</strong> : part)}</div>;
  }
  return <PlainText>{text}</PlainText>;
}

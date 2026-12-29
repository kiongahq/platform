import { PlainText } from "./shared";

const LONG_VALUE = 280;

/** One submitted report: labelled fields when it is a JSON object, plain text otherwise. */
export function ReportFields({text, collapse}: {text: string | object; collapse?: boolean}) {
  let report: unknown = text;
  if (typeof text === "string") try { report = JSON.parse(text); } catch { /* ordinary prose */ }
  const show = (value: string) => collapse && value.length > LONG_VALUE
    ? <details><summary>Show all {value.length.toLocaleString("en")} characters</summary><span className="team-text">{value}</span></details>
    : value;
  if (!report || typeof report !== "object" || Array.isArray(report) || !Object.keys(report).length)
    return <div className="team-text">{show(String(text))}</div>;
  return <dl>{Object.entries(report).map(([key,value]) => <div key={key}>
    <dt><strong>{key.replaceAll("_"," ")}</strong></dt>
    <dd className="team-text">{show(typeof value === "string" ? value : JSON.stringify(value))}</dd>
  </div>)}</dl>;
}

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
        <ReportFields text={report} />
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

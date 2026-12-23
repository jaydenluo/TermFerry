import { t } from '../i18n';
import React, { useCallback, useEffect, useRef, useState } from 'react';
import { EventsOn } from '../../wailsjs/runtime/runtime';
import { AnswerConnectionChallenge } from '../../wailsjs/go/main/App';

interface Challenge {
  id: string;
  host: string;
  instruction: string;
  questions: string[];
  echo: boolean[];
}

/** 订阅本次连接的认证提示，连接结束或组件卸载时回收监听。 */
export function useConnectionChallenge() {
  const [challenge, setChallenge] = useState<Challenge>();
  const flow = useRef<{ id: string; stop: () => void; pending?: Challenge }>();

  const stop = useCallback((id?: string) => {
    const current = flow.current;
    if (!current || (id && current.id !== id)) return;
    flow.current = undefined;
    current.stop();
    if (current.pending) void AnswerConnectionChallenge(current.pending.id, []).catch(() => {});
    if (id) setChallenge(undefined);
  }, []);
  useEffect(() => () => stop(), [stop]);

  const begin = useCallback((prefix = '') => {
    const id = prefix + Array.from(crypto.getRandomValues(new Uint32Array(4))).join('-');
    stop();
    const listen = EventsOn('ssh:challenge:' + id, (next: Challenge) => {
      if (flow.current?.id !== id) return;
      flow.current.pending = next;
      setChallenge(next);
    });
    flow.current = { id, stop: listen };
    setChallenge(undefined);
    return id;
  }, [stop]);

  const answer = (answers: string[]) => {
    if (!flow.current?.pending) return;
    const { id } = flow.current.pending;
    flow.current.pending = undefined;
    setChallenge(undefined);
    void AnswerConnectionChallenge(id, answers).catch(() => {});
  };

  return { challenge, begin, stop, answer };
}

export function ConnectionChallenge({ challenge, answer }: { challenge: Challenge; answer(answers: string[]): void }) {
  const [values, setValues] = useState(() => challenge.questions.map(() => ''));
  const submit = () => answer(values);
  return (
    <div className="connection-challenge" role="group" aria-label={t("SSH 登录验证")}>
      <strong>{challenge.host}</strong>
      {challenge.instruction && <p className="hint">{challenge.instruction}</p>}
      {challenge.questions.map((question, index) => (
        <label className="field" key={index}>
          <span className="field-label">{question}</span>
          <input className="input" type={challenge.echo[index] ? 'text' : 'password'} autoFocus={index === 0}
            autoComplete="off" value={values[index]}
            onChange={(event) => setValues(values.map((value, i) => i === index ? event.target.value : value))}
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                event.preventDefault();
                submit();
              }
            }}
          />
        </label>
      ))}
      <div className="connection-challenge-actions">
        <button className="btn btn-ghost" type="button" onClick={() => answer([])}>{t("取消认证")}</button>
        <button className="btn btn-primary" type="button" onClick={submit}>{t("继续连接")}</button>
      </div>
    </div>
  );
}

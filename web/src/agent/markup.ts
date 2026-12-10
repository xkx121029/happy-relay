// 上游模型的「函数调用标记」清洗。
//
// 有些模型（DeepSeek V4 系列最明显）会把工具调用写成自家训练时的标记语法：
//
//   <||DSML|| tool_calls>
//   <||DSML|| invoke name="list_models">
//   <||DSML|| parameter name="limit">20</||DSML|| parameter>
//   </||DSML|| invoke>
//   </||DSML|| tool_calls>
//
// 后端的 agent_protocol.go 会把它翻译成等价指令；但**历史会话**里可能残留
// 旧版本直接存下来的脏文本，而且 renderMarkdown 会把尖括号转义后原样显示，
// 用户看到的就是一屏 <||DSML||> 标签。这里再兜一层，保证界面上永远不出现标签。
//
// 判定规则与后端保持一致：只剥白名单里的标签名（dsml / tool_call(s) /
// function_call(s) / invoke / parameter / ChatML 控制符），
// 普通的 <div>、a < b 不受影响。

const TAG_OPEN = '<\\s*[|/\\s]*(?:DSML[|/\\s]*)?'
const TAG_NAMES =
  '(?:dsml|tool[_\\-\\s]?calls?|function[_\\-\\s]?calls?|calls?|invoke|parameter|im[_\\-\\s]?(?:end|start)|endoftext|eot[_\\-\\s]?id)\\b'

const MARKUP_RE = new RegExp(TAG_OPEN + TAG_NAMES, 'i')
const ANY_TAG_RE = new RegExp(TAG_OPEN + TAG_NAMES + '[^>]*>', 'gi')

/** 文本里是否含上游函数调用标记。 */
export function hasAgentMarkup(s: string): boolean {
  return !!s && MARKUP_RE.test(s)
}

/** 剥掉标记只留正文；不含标记时原样返回（避免无谓的字符串重建）。 */
export function stripAgentMarkup(s: string): string {
  if (!hasAgentMarkup(s)) return s
  return s
    .replace(ANY_TAG_RE, '')
    .replace(/\n[ \t]*(\n[ \t]*){2,}/g, '\n\n')
    .trim()
}

// Offline fixture model for `ogma --acp`, copied from tests/acp-fixture.ts
// in the Ogma repository (fixtureModel). It needs no credentials.
// Prompt markers: "write TEXT" writes TEXT to out.txt through the write_file
// tool (which asks for permission); "[slow]" waits until cancelled;
// "[fail]" fails the model call; anything else is echoed.
export default {id:"acp-fixture",apiVersion:1,setup(host){
  host.registerProvider("fixture",async()=>({id:"fixture",model:"m",contextWindow:32000,
    async *stream({messages,signal}){
      signal.throwIfAborted();
      const last=messages.at(-1);
      const usage={input:0,output:0,cost:0};
      const call=(name,args)=>({type:"done",message:{role:"assistant",text:"",timestamp:1,toolCalls:[{id:"call-"+messages.length,name,arguments:args}]},usage});
      if(last.role==="user"){
        const t=last.text;
        if(t.includes("[fail]")) throw Error("fixture failure");
        if(t.includes("[terminal]")) return yield call("terminal_start",{command:"sleep 600"});
        if(t.includes("[subagent]")) return yield call("subagent",{task:"[slow] child task"});
        if(t.includes("[slow]")) await new Promise((done,fail)=>{const timer=setTimeout(done,60000);signal.addEventListener("abort",()=>{clearTimeout(timer);fail(signal.reason)},{once:true})});
        if(t.startsWith("write ")) return yield call("write_file",{path:"out.txt",content:t.slice(6)});
      }
      const text=last.role==="tool"?"tool said: "+last.text.split("\n")[0]:"echo: "+last.text;
      yield {type:"text",text};
      yield {type:"done",message:{role:"assistant",text,timestamp:1},usage};
    }}));
}};
